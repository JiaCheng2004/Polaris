package evaluation

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

// secretPrefix is how all keys begin. Eight more characters tell people which one it is.
const secretPrefix = "polaris-sk-live-"

// keyRequest is what the requests for all kinds of keys have in common.
type keyRequest struct {
	Name      string     `json:"name"`
	RateLimit string     `json:"rate_limit"`
	IsAdmin   bool       `json:"is_admin"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// issue returns a new key and its secret, of which only the hash is stored.
func (r keyRequest) issue() (key store.VirtualKey, secret string, err error) {
	if key.Name, err = required("name", r.Name); err != nil {
		return key, "", err
	}
	if key.RateLimit = strings.TrimSpace(r.RateLimit); key.RateLimit != "" {
		if _, _, err := config.ParseRateLimit(key.RateLimit); err != nil {
			return key, "", invalid("rate_limit", "must have the form count/window, such as 100/min")
		}
	}
	key.CreatedAt = now()
	if r.ExpiresAt != nil {
		expires := r.ExpiresAt.UTC().Truncate(time.Microsecond)
		if !expires.After(key.CreatedAt) || expires.Year() > 9999 {
			return key, "", invalid("expires_at", "must be in the future")
		}
		key.ExpiresAt = &expires
	}
	var random [24]byte
	_, _ = rand.Read(random[:]) // never fails
	secret = secretPrefix + hex.EncodeToString(random[:])
	key.KeyHash, key.KeyPrefix, key.IsAdmin = middleware.HashAPIKey(secret), secret[:len(secretPrefix)+8], r.IsAdmin
	return key, secret, nil
}

type virtualKeyDocument struct {
	ID                string     `json:"id"`
	ProjectID         string     `json:"project_id,omitempty"`
	Name              string     `json:"name"`
	Key               string     `json:"key,omitempty"`
	KeyPrefix         string     `json:"key_prefix"`
	RateLimit         string     `json:"rate_limit,omitempty"`
	AllowedModels     []string   `json:"allowed_models"`
	AllowedModalities []string   `json:"allowed_modalities,omitempty"`
	AllowedToolsets   []string   `json:"allowed_toolsets,omitempty"`
	AllowedMCP        []string   `json:"allowed_mcp_bindings,omitempty"`
	IsAdmin           bool       `json:"is_admin"`
	CreatedAt         time.Time  `json:"created_at"`
	LastUsedAt        *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	IsRevoked         bool       `json:"is_revoked,omitempty"`
}

func describeVirtualKey(key store.VirtualKey) virtualKeyDocument {
	return virtualKeyDocument{
		ID: key.ID, ProjectID: key.ProjectID, Name: key.Name, KeyPrefix: key.KeyPrefix, RateLimit: key.RateLimit,
		AllowedModels: endpoint.Slice(key.AllowedModels), AllowedModalities: modalityNames(key.AllowedModalities),
		AllowedToolsets: key.AllowedToolsets, AllowedMCP: key.AllowedMCP, IsAdmin: key.IsAdmin, IsRevoked: key.IsRevoked,
		CreatedAt: key.CreatedAt.UTC(), LastUsedAt: endpoint.UTC(key.LastUsedAt), ExpiresAt: endpoint.UTC(key.ExpiresAt),
	}
}

// CreateVirtualKey handles POST /v1/virtual_keys.
func (h *Handler) CreateVirtualKey(c *gin.Context) error {
	var request struct {
		ProjectID string `json:"project_id"`
		keyRequest
		scopes
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	key, secret, err := request.issue()
	if err != nil {
		return err
	}
	if key.AllowedModalities, err = request.normalize(); err != nil {
		return err
	}
	key.AllowedModels, key.AllowedToolsets, key.AllowedMCP = request.AllowedModels, request.AllowedToolsets, request.AllowedMCP
	if key.ProjectID, key.Name, err = h.member(c.Request.Context(), request.ProjectID, key.Name); err != nil {
		return err
	}
	key.ID = "vk_" + store.NewID()
	document := describeVirtualKey(key)
	document.Key = secret
	return h.createVirtualKey(c, key, document)
}

func (h *Handler) createVirtualKey(c *gin.Context, key store.VirtualKey, document any) error {
	secretAnswer(c)
	return h.create(c, key.ProjectID, "virtual_key", key.ID, map[string]any{"name": key.Name}, document, func(ctx context.Context) error {
		defer h.deps.VirtualKeys.Clear()
		return h.deps.Store.CreateVirtualKey(ctx, key)
	})
}

// secretAnswer keeps an answer with a new secret out of caches.
func secretAnswer(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
}

// ListVirtualKeys handles GET /v1/virtual_keys.
func (h *Handler) ListVirtualKeys(c *gin.Context) error {
	project, err := endpoint.QueryText(c, "project_id")
	if err != nil {
		return err
	}
	return listKeys(c, project, describeVirtualKey, h.deps.Store.ListVirtualKeys)
}

func listKeys[Key, Document any](c *gin.Context, owner string, describe func(Key) Document, load func(ctx context.Context, owner string, includeRevoked bool) ([]Key, error)) error {
	revoked, err := endpoint.QueryBool(c, "include_revoked")
	if err != nil {
		return err
	}
	return list(c, describe, func(ctx context.Context) ([]Key, error) { return load(ctx, owner, revoked) })
}

// RevokeVirtualKey handles DELETE /v1/virtual_keys/:id.
func (h *Handler) RevokeVirtualKey(c *gin.Context) error {
	return h.revoke(c, "virtual_key", h.deps.Store.RevokeVirtualKey, h.deps.VirtualKeys.Clear)
}

func (h *Handler) revoke(c *gin.Context, resource string, revoke func(ctx context.Context, id string) (project string, err error), forget func()) error {
	ctx, id := c.Request.Context(), strings.TrimSpace(c.Param("id"))
	project, err := "", store.ErrNotFound
	if endpoint.Comparable(id) {
		project, err = revoke(ctx, id)
	}
	forget()
	if errors.Is(err, store.ErrNotFound) {
		return apierror.NewError(http.StatusNotFound, "invalid_request_error", "key_not_found", "id", "API key was not found.")
	}
	if err != nil {
		return endpoint.StoreError(ctx, err)
	}
	h.audit(c, project, resource+".revoked", resource, id, nil)
	c.Status(http.StatusNoContent)
	return nil
}

// apiKeyDocument is a key as /v1/keys shows it.
type apiKeyDocument struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Key           string     `json:"key,omitempty"`
	KeyPrefix     string     `json:"key_prefix"`
	OwnerID       string     `json:"owner_id,omitempty"`
	RateLimit     string     `json:"rate_limit,omitempty"`
	AllowedModels []string   `json:"allowed_models"`
	IsAdmin       bool       `json:"is_admin"`
	CreatedAt     time.Time  `json:"created_at"`
	LastUsedAt    *time.Time `json:"last_used_at"`
	ExpiresAt     *time.Time `json:"expires_at"`
	IsRevoked     bool       `json:"is_revoked,omitempty"`
}

func describeKey(key store.VirtualKey) apiKeyDocument {
	return apiKeyDocument{
		ID: key.ID, Name: key.Name, KeyPrefix: key.KeyPrefix, OwnerID: key.ProjectID, RateLimit: key.RateLimit,
		AllowedModels: endpoint.Slice(key.AllowedModels), IsAdmin: key.IsAdmin, IsRevoked: key.IsRevoked,
		CreatedAt: key.CreatedAt.UTC(), LastUsedAt: endpoint.UTC(key.LastUsedAt), ExpiresAt: endpoint.UTC(key.ExpiresAt),
	}
}

func describeUserKey(key store.APIKey) apiKeyDocument {
	return describeKey(store.VirtualKey{
		ID: key.ID, Name: key.Name, KeyPrefix: key.KeyPrefix, ProjectID: key.OwnerID, RateLimit: key.RateLimit,
		AllowedModels: key.AllowedModels, IsAdmin: key.IsAdmin, IsRevoked: key.IsRevoked,
		CreatedAt: key.CreatedAt, LastUsedAt: key.LastUsedAt, ExpiresAt: key.ExpiresAt,
	})
}

// keyKind says which keys /v1/keys manages: those of users or virtual ones, depending on
// auth.mode. In the other modes there are none.
func (h *Handler) keyKind(c *gin.Context) (settings *config.Config, virtual bool, err error) {
	snapshot := middleware.RuntimeSnapshot(c, h.deps.Runtime)
	if snapshot == nil {
		return nil, false, apierror.NewError(http.StatusServiceUnavailable, "internal_error", "runtime_unavailable", "", "Runtime configuration is unavailable.")
	}
	mode := snapshot.Config.Auth.Mode
	if mode != config.AuthModeMultiUser && mode != config.AuthModeVirtualKeys || !middleware.GetAuthContext(c).IsAdmin {
		return nil, false, apierror.NewError(http.StatusForbidden, "permission_error", "admin_required", "",
			"This endpoint requires the key of an administrator, and an authentication mode with stored keys.")
	}
	return snapshot.Config, mode == config.AuthModeVirtualKeys, nil
}

// CreateKey handles POST /v1/keys. The owner of a virtual key is its project.
func (h *Handler) CreateKey(c *gin.Context) error {
	settings, virtual, err := h.keyKind(c)
	if err != nil {
		return err
	}
	var request struct {
		OwnerID       string   `json:"owner_id"`
		ProjectID     string   `json:"project_id"`
		AllowedModels []string `json:"allowed_models"`
		keyRequest
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	key, secret, err := request.issue()
	if err != nil {
		return err
	}
	key.RateLimit = cmp.Or(key.RateLimit, settings.Cache.RateLimit.Default)
	if key.AllowedModels, err = models(request.AllowedModels); err != nil {
		return err
	}
	if key.ProjectID = cmp.Or(strings.TrimSpace(request.ProjectID), strings.TrimSpace(request.OwnerID)); !endpoint.Comparable(key.ProjectID) {
		return invalid("owner_id", "must be text of at most 256 characters")
	}
	if virtual {
		key.ID, key.ProjectID = "vk_"+store.NewID(), cmp.Or(key.ProjectID, middleware.DefaultProject)
		ctx := c.Request.Context()
		if err := store.EnsureProject(ctx, h.deps.Store, key.ProjectID, "Compatibility project created from /v1/keys."); err != nil {
			return endpoint.StoreError(ctx, err)
		}
	} else {
		key.ID = "key_" + store.NewID()
	}
	document := describeKey(key)
	document.Key = secret
	if virtual {
		return h.createVirtualKey(c, key, document)
	}
	secretAnswer(c)
	return h.create(c, "", "api_key", key.ID, map[string]any{"name": key.Name}, document, func(ctx context.Context) error {
		defer h.deps.APIKeys.Clear()
		return h.deps.Store.CreateAPIKey(ctx, store.APIKey{
			ID: key.ID, Name: key.Name, KeyHash: key.KeyHash, KeyPrefix: key.KeyPrefix, OwnerID: key.ProjectID,
			RateLimit: key.RateLimit, AllowedModels: key.AllowedModels, IsAdmin: key.IsAdmin,
			CreatedAt: key.CreatedAt, ExpiresAt: key.ExpiresAt,
		})
	})
}

// ListKeys handles GET /v1/keys.
func (h *Handler) ListKeys(c *gin.Context) error {
	_, virtual, err := h.keyKind(c)
	if err != nil {
		return err
	}
	project, err := endpoint.QueryText(c, "project_id")
	if err != nil {
		return err
	}
	owner, err := endpoint.QueryText(c, "owner_id")
	if err != nil {
		return err
	}
	if owner = cmp.Or(project, owner); virtual {
		return listKeys(c, owner, describeKey, h.deps.Store.ListVirtualKeys)
	}
	return listKeys(c, owner, describeUserKey, h.deps.Store.ListAPIKeys)
}

// RevokeKey handles DELETE /v1/keys/:id.
func (h *Handler) RevokeKey(c *gin.Context) error {
	_, virtual, err := h.keyKind(c)
	if err != nil {
		return err
	}
	if virtual {
		return h.RevokeVirtualKey(c)
	}
	return h.revoke(c, "api_key", func(ctx context.Context, id string) (string, error) {
		return "", h.deps.Store.RevokeAPIKey(ctx, id) // these keys belong to no project
	}, h.deps.APIKeys.Clear)
}
