package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
)

const authCacheTTL = 60 * time.Second

// ProjectAuthenticator is the identity authority of the project mode.
type ProjectAuthenticator interface {
	Authenticate(context.Context, string) (identity.Principal, error)
	RecordCredentialUsed(context.Context, identity.Principal) error
}

// EvaluationAuthStore holds the keys of the multi-user and virtual-key modes.
// The project mode never reads it, so production can do without one.
type EvaluationAuthStore interface {
	GetAPIKeyByHash(context.Context, string) (*store.APIKey, error)
	UpdateAPIKeyLastUsed(context.Context, string, time.Time) error
	GetVirtualKeyByHash(context.Context, string) (*store.VirtualKey, error)
	UpdateVirtualKeyLastUsed(context.Context, string, time.Time) error
	ListPolicies(context.Context, string) ([]store.Policy, error)
}

// APIKeyCache and VirtualKeyCache remember keys by the hash of their secret.
type (
	APIKeyCache     = store.TTLCache[store.APIKey]
	VirtualKeyCache = store.TTLCache[store.VirtualKey]
)

func NewAPIKeyCache(ttl time.Duration) *APIKeyCache { return store.NewTTLCache[store.APIKey](ttl) }

func NewVirtualKeyCache(ttl time.Duration) *VirtualKeyCache {
	return store.NewTTLCache[store.VirtualKey](ttl)
}

type authenticator struct {
	projects    ProjectAuthenticator
	store       EvaluationAuthStore
	keys        *APIKeyCache
	virtualKeys *VirtualKeyCache
	policies    *store.TTLCache[projectPolicies]
	logger      *slog.Logger
}

// Auth establishes who sends a request, in the way that auth.mode asks for.
func Auth(holder *gwruntime.Holder, evaluation EvaluationAuthStore, keys *APIKeyCache, virtualKeys *VirtualKeyCache, logger *slog.Logger, projects ProjectAuthenticator) gin.HandlerFunc {
	authenticate := Authenticator(holder, evaluation, keys, virtualKeys, logger, projects)
	return httputil.Handle(func(c *gin.Context) error {
		auth, err := authenticate(c)
		if err != nil {
			return err
		}
		SetAuthContext(c, auth)
		c.Next()
		return nil
	})
}

// Authenticate says who has sent a request.
type Authenticate func(*gin.Context) (AuthContext, error)

// Authenticator returns the authentication of the configured mode.
func Authenticator(holder *gwruntime.Holder, evaluation EvaluationAuthStore, keys *APIKeyCache, virtualKeys *VirtualKeyCache, logger *slog.Logger, projects ProjectAuthenticator) Authenticate {
	if logger == nil {
		logger = slog.Default()
	}
	if keys == nil {
		keys = NewAPIKeyCache(authCacheTTL)
	}
	if virtualKeys == nil {
		virtualKeys = NewVirtualKeyCache(authCacheTTL)
	}
	a := &authenticator{
		projects:    projects,
		store:       evaluation,
		keys:        keys,
		virtualKeys: virtualKeys,
		policies:    store.NewTTLCache[projectPolicies](controlPlaneCacheTTL),
		logger:      logger,
	}
	return func(c *gin.Context) (AuthContext, error) {
		snapshot := RuntimeSnapshot(c, holder)
		if snapshot == nil {
			return AuthContext{}, runtimeUnavailable()
		}
		return a.authenticate(c, snapshot)
	}
}

func (a *authenticator) authenticate(c *gin.Context, snapshot *gwruntime.Snapshot) (auth AuthContext, err error) {
	cfg := snapshot.Config.Auth
	ctx, span := obs.StartInternalSpan(c.Request.Context(), "auth.lookup", attribute.String("polaris.auth_mode", string(cfg.Mode)))
	defer span.End()

	switch cfg.Mode {
	case config.AuthModeNone:
		if err = guardKeyless(c.Request, snapshot.Config.Server); err == nil {
			auth = AuthContext{KeyID: "anonymous", TokenSource: "anonymous", AllowedModels: everything(), AllowedToolsets: everything(), AllowedMCPBindings: everything()}
		}
	case config.AuthModeExternal:
		auth, err = externalCaller(c.Request, cfg.External, time.Now())
	default:
		var key string
		if key, err = bearerToken(c); err == nil {
			auth, err = a.authenticateKey(ctx, key, snapshot, isControlPlaneRequest(c))
		}
	}
	if err != nil {
		obs.RecordSpanError(span, err)
		return AuthContext{}, err
	}
	auth.Mode = string(cfg.Mode)
	span.SetAttributes(
		attribute.String("polaris.auth_source", auth.TokenSource),
		attribute.String("polaris.project_id", auth.ProjectID),
		attribute.String("polaris.key_id", auth.KeyID),
	)
	return auth, nil
}

func (a *authenticator) authenticateKey(ctx context.Context, key string, snapshot *gwruntime.Snapshot, controlPlane bool) (AuthContext, error) {
	cfg := snapshot.Config.Auth
	switch cfg.Mode {
	case config.AuthModeProject:
		return a.projectKey(ctx, key)
	case config.AuthModeStatic:
		return staticKey(snapshot, key)
	case config.AuthModeMultiUser:
		return a.apiKey(ctx, key)
	case config.AuthModeVirtualKeys:
		if controlPlane && matchesStoredKeyHash(cfg.BootstrapAdminKeyHash, key) {
			return bootstrapAdmin(key), nil
		}
		return a.virtualKey(ctx, key)
	default:
		a.logger.Error("unsupported auth mode", "mode", cfg.Mode)
		return AuthContext{}, apierror.NewError(http.StatusInternalServerError, "internal_error", "unsupported_auth_mode", "", "Configured auth mode is not supported by this runtime build.")
	}
}

func (a *authenticator) projectKey(ctx context.Context, key string) (AuthContext, error) {
	if a.projects == nil {
		return AuthContext{}, apierror.NewError(http.StatusServiceUnavailable, "internal_error", "project_auth_unavailable", "", "Project authentication is unavailable.")
	}
	principal, err := a.projects.Authenticate(ctx, key)
	switch {
	case errors.Is(err, identity.ErrCredentialRevoked):
		return AuthContext{}, keyRevoked()
	case errors.Is(err, identity.ErrCredentialExpired):
		return AuthContext{}, keyExpired()
	case errors.Is(err, identity.ErrInvalidAPIKey), errors.Is(err, identity.ErrCredentialNotFound):
		return AuthContext{}, invalidKey()
	case err != nil:
		return AuthContext{}, a.lookupFailed(ctx, err)
	}
	a.touch("project credential", func(ctx context.Context) error {
		return a.projects.RecordCredentialUsed(ctx, principal)
	})
	return AuthContext{
		OrganizationID:     principal.OrganizationID,
		ProjectID:          principal.ProjectID,
		PrincipalID:        principal.ID,
		PrincipalKind:      principal.Kind,
		KeyID:              principal.CredentialID,
		OwnerID:            principal.ID,
		KeyPrefix:          projectKeyPrefix(key),
		AllowedModels:      everything(),
		AllowedModalities:  allModalities(),
		AllowedToolsets:    everything(),
		AllowedMCPBindings: everything(),
		IsAdmin:            principal.Authorize(principal.ProjectID, identity.ActionProjectAdmin) == nil,
		TokenSource:        principal.TokenSource,
		Actions:            slices.Clone(principal.Actions),
		Roles:              slices.Clone(principal.Roles),
	}, nil
}

func staticKey(snapshot *gwruntime.Snapshot, key string) (AuthContext, error) {
	configured, ok := snapshot.StaticKeys[HashAPIKey(key)]
	if !ok {
		return AuthContext{}, invalidKey()
	}
	return AuthContext{
		KeyID:             configured.Name,
		KeyPrefix:         keyPrefix(key),
		RateLimit:         configured.RateLimit,
		AllowedModels:     orEverything(configured.AllowedModels),
		AllowedModalities: allModalities(),
		TokenSource:       "static",
	}, nil
}

func (a *authenticator) apiKey(ctx context.Context, key string) (AuthContext, error) {
	if a.store == nil {
		return AuthContext{}, storeUnavailable()
	}
	stored, err := cachedKey(ctx, a.keys, HashAPIKey(key), a.store.GetAPIKeyByHash)
	if err != nil {
		return AuthContext{}, a.refused(ctx, err)
	}
	if err := usable(stored.IsRevoked, stored.ExpiresAt); err != nil {
		return AuthContext{}, err
	}
	a.touch("API key", func(ctx context.Context) error {
		return a.store.UpdateAPIKeyLastUsed(ctx, stored.ID, time.Now().UTC())
	})
	prefix := stored.KeyPrefix
	if prefix == "" {
		prefix = keyPrefix(key)
	}
	auth := AuthContext{
		KeyID:             stored.ID,
		OwnerID:           stored.OwnerID,
		KeyPrefix:         prefix,
		RateLimit:         stored.RateLimit,
		AllowedModels:     orEverything(stored.AllowedModels),
		AllowedModalities: allModalities(),
		IsAdmin:           stored.IsAdmin,
		TokenSource:       "api_key",
	}
	if stored.IsAdmin {
		// A key has to name the tools that it may use. These keys have no place for
		// that, so nobody else could be kept away from any of them.
		auth.AllowedToolsets, auth.AllowedMCPBindings = everything(), everything()
	}
	return auth, nil
}

func (a *authenticator) virtualKey(ctx context.Context, key string) (AuthContext, error) {
	if a.store == nil {
		return AuthContext{}, storeUnavailable()
	}
	stored, err := cachedKey(ctx, a.virtualKeys, HashAPIKey(key), a.store.GetVirtualKeyByHash)
	if err != nil {
		return AuthContext{}, a.refused(ctx, err)
	}
	if err := usable(stored.IsRevoked, stored.ExpiresAt); err != nil {
		return AuthContext{}, err
	}
	policies, err := aggregateProjectPolicies(ctx, a.store, stored.ProjectID, a.policies)
	switch {
	case err == nil:
	case errors.Is(ctx.Err(), context.Canceled):
		return AuthContext{}, apierror.Disconnected(err)
	default:
		a.logger.ErrorContext(ctx, "project policy lookup failed", "project_id", stored.ProjectID, "error", err)
		return AuthContext{}, apierror.NewError(http.StatusServiceUnavailable, "internal_error", "policy_authority_unavailable", "", "Project policies are temporarily unavailable.")
	}
	a.touch("virtual key", func(ctx context.Context) error {
		return a.store.UpdateVirtualKeyLastUsed(ctx, stored.ID, time.Now().UTC())
	})
	return AuthContext{
		ProjectID:          stored.ProjectID,
		VirtualKeyID:       stored.ID,
		KeyID:              stored.ID,
		KeyPrefix:          stored.KeyPrefix,
		RateLimit:          stored.RateLimit,
		AllowedModels:      orEverything(stored.AllowedModels),
		AllowedModalities:  orAllModalities(stored.AllowedModalities),
		AllowedToolsets:    slices.Clone(stored.AllowedToolsets),
		AllowedMCPBindings: slices.Clone(stored.AllowedMCP),
		PolicyModels:       policies.models,
		PolicyModalities:   policies.modalities,
		PolicyToolsets:     policies.toolsets,
		PolicyMCPBindings:  policies.bindings,
		IsAdmin:            stored.IsAdmin,
		TokenSource:        "virtual_key",
	}, nil
}

// bootstrapAdmin serves the control plane until the first key exists.
func bootstrapAdmin(key string) AuthContext {
	return AuthContext{
		KeyID:              "bootstrap-admin",
		VirtualKeyID:       "bootstrap-admin",
		KeyPrefix:          keyPrefix(key),
		AllowedModels:      everything(),
		AllowedModalities:  allModalities(),
		AllowedToolsets:    everything(),
		AllowedMCPBindings: everything(),
		IsAdmin:            true,
		TokenSource:        "bootstrap_admin",
	}
}

// cachedKey caches revoked and expired keys, too, because clients that hold one
// tend to go on using it.
func cachedKey[K any](ctx context.Context, cache *store.TTLCache[K], hash string, load func(context.Context, string) (*K, error)) (K, error) {
	return cache.Load(hash, func() (K, error) {
		key, err := load(ctx, hash)
		if err != nil {
			var none K
			return none, err
		}
		return *key, nil
	})
}

func usable(revoked bool, expiresAt *time.Time) error {
	if revoked {
		return keyRevoked()
	}
	if expiresAt != nil && time.Now().After(*expiresAt) {
		return keyExpired()
	}
	return nil
}

// refused tells an unknown key from a store that cannot be asked.
func (a *authenticator) refused(ctx context.Context, err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return invalidKey()
	}
	return a.lookupFailed(ctx, err)
}

func (a *authenticator) lookupFailed(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return apierror.Disconnected(err)
	}
	a.logger.ErrorContext(ctx, "API key lookup failed", "error", err)
	return apierror.NewError(http.StatusServiceUnavailable, "internal_error", "auth_lookup_failed", "", "Unable to validate API key.")
}

func unauthenticated(code, message string) error {
	return apierror.NewError(http.StatusUnauthorized, "authentication_error", code, "", message)
}

func invalidKey() error { return unauthenticated("invalid_api_key", "Invalid API key.") }
func keyRevoked() error { return unauthenticated("key_revoked", "API key has been revoked.") }
func keyExpired() error { return unauthenticated("key_expired", "API key has expired.") }

func storeUnavailable() error {
	return apierror.NewError(http.StatusServiceUnavailable, "internal_error", "store_unavailable", "", "API key store is unavailable.")
}

func runtimeUnavailable() error {
	return apierror.NewError(http.StatusServiceUnavailable, "internal_error", "runtime_unavailable", "", "Runtime configuration is unavailable.")
}

func bearerToken(c *gin.Context) (string, error) {
	token, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	if token = strings.TrimSpace(token); !ok || token == "" {
		return "", unauthenticated("missing_api_key", "Missing Authorization bearer token.")
	}
	return token, nil
}

func isControlPlaneRequest(c *gin.Context) bool {
	return slices.ContainsFunc([]string{
		"/v1/projects", "/v1/virtual_keys", "/v1/policies", "/v1/budgets", "/v1/tools",
		"/v1/toolsets", "/v1/mcp/bindings", "/v1/admin", "/v1/keys",
	}, func(prefix string) bool { return strings.HasPrefix(c.Request.URL.Path, prefix) })
}

func everything() []string { return []string{"*"} }

func orEverything(patterns []string) []string {
	if len(patterns) == 0 {
		return everything()
	}
	return patterns
}

func orAllModalities(kinds []modality.Modality) []modality.Modality {
	if len(kinds) == 0 {
		return allModalities()
	}
	return kinds
}

func allModalities() []modality.Modality {
	return []modality.Modality{
		modality.ModalityChat,
		modality.ModalityEmbed,
		modality.ModalityImage,
		modality.ModalityVoice,
		modality.ModalityVideo,
		modality.ModalityAudio,
		modality.ModalityFiles,
	}
}
