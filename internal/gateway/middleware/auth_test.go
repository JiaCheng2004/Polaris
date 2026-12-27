package middleware

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

const presentedKey = "presented-secret"

// keyStore answers every lookup with the same key, policies and error. A method
// that a test does not expect fails on the nil interface.
type keyStore struct {
	EvaluationAuthStore
	apiKey     *store.APIKey
	virtualKey *store.VirtualKey
	lookupErr  error
	policies   []store.Policy
	policyErr  error
	lookups    int
	used       chan string
}

func (s *keyStore) GetAPIKeyByHash(_ context.Context, hash string) (*store.APIKey, error) {
	s.lookups++
	if hash != HashAPIKey(presentedKey) {
		return nil, store.ErrNotFound
	}
	return s.apiKey, s.lookupErr
}

func (s *keyStore) GetVirtualKeyByHash(_ context.Context, hash string) (*store.VirtualKey, error) {
	s.lookups++
	if hash != HashAPIKey(presentedKey) {
		return nil, store.ErrNotFound
	}
	return s.virtualKey, s.lookupErr
}

func (s *keyStore) UpdateAPIKeyLastUsed(_ context.Context, id string, _ time.Time) error {
	s.used <- id
	return nil
}

func (s *keyStore) UpdateVirtualKeyLastUsed(_ context.Context, id string, _ time.Time) error {
	s.used <- id
	return nil
}

func (s *keyStore) ListPolicies(context.Context, string) ([]store.Policy, error) {
	return s.policies, s.policyErr
}

type projectIdentity struct {
	principal identity.Principal
	err       error
	used      chan string
}

func (p *projectIdentity) Authenticate(context.Context, string) (identity.Principal, error) {
	return p.principal, p.err
}

func (p *projectIdentity) RecordCredentialUsed(_ context.Context, principal identity.Principal) error {
	p.used <- principal.CredentialID
	return nil
}

type authFixture struct {
	mode        config.AuthMode
	adapt       func(*config.Config)
	store       EvaluationAuthStore
	virtualKeys *VirtualKeyCache
	projects    ProjectAuthenticator
	logger      *slog.Logger
}

// router answers with 204 and stores who sent the request in seen.
func (f authFixture) router(seen *AuthContext) *gin.Engine {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Auth.Mode = f.mode
	if f.adapt != nil {
		f.adapt(&cfg)
	}
	holder := gwruntime.NewHolder(&cfg, nil)
	engine := gin.New()
	engine.Use(Auth(holder, f.store, nil, f.virtualKeys, cmp.Or(f.logger, discardLog()), f.projects))
	handler := func(c *gin.Context) {
		*seen = GetAuthContext(c)
		c.Status(http.StatusNoContent)
	}
	engine.GET("/v1/models", handler)
	engine.GET("/v1/projects", handler)
	return engine
}

func authorized(path, authorization string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "http://localhost:8080"+path, nil)
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	return request
}

func serve(engine http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	return response
}

func TestAuthRefusals(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	down := errors.New("connection refused")
	static := func(cfg *config.Config) {
		cfg.Auth.StaticKeys = []config.StaticKeyConfig{{Name: "other", KeyHash: HashAPIKey("other"), AllowedModels: []string{"*"}}}
	}
	for name, test := range map[string]struct {
		fixture authFixture
		status  int
		code    string
	}{
		"static, unknown key":     {authFixture{mode: config.AuthModeStatic, adapt: static}, 401, "invalid_api_key"},
		"multi-user, no store":    {authFixture{mode: config.AuthModeMultiUser}, 503, "store_unavailable"},
		"multi-user, unknown key": {authFixture{mode: config.AuthModeMultiUser, store: &keyStore{lookupErr: store.ErrNotFound}}, 401, "invalid_api_key"},
		"multi-user, store down":  {authFixture{mode: config.AuthModeMultiUser, store: &keyStore{lookupErr: down}}, 503, "auth_lookup_failed"},
		"multi-user, revoked":     {authFixture{mode: config.AuthModeMultiUser, store: &keyStore{apiKey: &store.APIKey{IsRevoked: true}}}, 401, "key_revoked"},
		"multi-user, expired":     {authFixture{mode: config.AuthModeMultiUser, store: &keyStore{apiKey: &store.APIKey{ExpiresAt: &past}}}, 401, "key_expired"},
		"virtual, no store":       {authFixture{mode: config.AuthModeVirtualKeys}, 503, "store_unavailable"},
		"virtual, unknown key":    {authFixture{mode: config.AuthModeVirtualKeys, store: &keyStore{lookupErr: store.ErrNotFound}}, 401, "invalid_api_key"},
		"virtual, store down":     {authFixture{mode: config.AuthModeVirtualKeys, store: &keyStore{lookupErr: down}}, 503, "auth_lookup_failed"},
		"virtual, revoked":        {authFixture{mode: config.AuthModeVirtualKeys, store: &keyStore{virtualKey: &store.VirtualKey{IsRevoked: true}}}, 401, "key_revoked"},
		"virtual, expired":        {authFixture{mode: config.AuthModeVirtualKeys, store: &keyStore{virtualKey: &store.VirtualKey{ExpiresAt: &past}}}, 401, "key_expired"},
		"virtual, no policies":    {authFixture{mode: config.AuthModeVirtualKeys, store: &keyStore{virtualKey: &store.VirtualKey{ProjectID: "project"}, policyErr: down}}, 503, "policy_authority_unavailable"},
		"project, no authority":   {authFixture{mode: config.AuthModeProject}, 503, "project_auth_unavailable"},
		"project, malformed key":  {authFixture{mode: config.AuthModeProject, projects: &projectIdentity{err: identity.ErrInvalidAPIKey}}, 401, "invalid_api_key"},
		"project, unknown key":    {authFixture{mode: config.AuthModeProject, projects: &projectIdentity{err: identity.ErrCredentialNotFound}}, 401, "invalid_api_key"},
		"project, revoked":        {authFixture{mode: config.AuthModeProject, projects: &projectIdentity{err: identity.ErrCredentialRevoked}}, 401, "key_revoked"},
		"project, expired":        {authFixture{mode: config.AuthModeProject, projects: &projectIdentity{err: identity.ErrCredentialExpired}}, 401, "key_expired"},
		"project, database down":  {authFixture{mode: config.AuthModeProject, projects: &projectIdentity{err: down}}, 503, "auth_lookup_failed"},
		"external, not signed": {authFixture{mode: config.AuthModeExternal, adapt: func(cfg *config.Config) {
			cfg.Auth.External.Provider, cfg.Auth.External.SharedSecret = "signed_headers", "s"
		}}, 401, "missing_external_auth"},
		"unknown mode": {authFixture{mode: "carrier-pigeon"}, 500, "unsupported_auth_mode"},
	} {
		t.Run(name, func(t *testing.T) {
			var seen AuthContext
			engine := test.fixture.router(&seen)
			assertErrorCode(t, serve(engine, authorized("/v1/models", "Bearer "+presentedKey)), test.status, test.code)
			if seen.Mode != "" {
				t.Fatalf("the handler ran as %+v", seen)
			}
		})
	}
}

// revokedMeanwhile revokes the key after it has been read for the first time, and before
// the reader has got it.
type revokedMeanwhile struct {
	keyStore
	cache *VirtualKeyCache
}

func (s *revokedMeanwhile) GetVirtualKeyByHash(context.Context, string) (*store.VirtualKey, error) {
	read := *s.virtualKey
	if !read.IsRevoked {
		s.virtualKey.IsRevoked = true
		s.cache.Clear()
	}
	return &read, nil
}

func TestAuthForgetsAKeyThatIsRevokedWhileItIsRead(t *testing.T) {
	cache := NewVirtualKeyCache(time.Minute)
	keys := &revokedMeanwhile{keyStore{virtualKey: &store.VirtualKey{ID: "key", ProjectID: "project"}, used: make(chan string, 1)}, cache}
	engine := authFixture{mode: config.AuthModeVirtualKeys, store: keys, virtualKeys: cache}.router(new(AuthContext))
	if response := serve(engine, authorized("/v1/models", "Bearer "+presentedKey)); response.Code != http.StatusNoContent {
		t.Errorf("the request that came before the revocation = %d", response.Code)
	}
	assertErrorCode(t, serve(engine, authorized("/v1/models", "Bearer "+presentedKey)), 401, "key_revoked")
}

func TestAuthOfACallerWhoHasGone(t *testing.T) {
	for name, fixture := range map[string]authFixture{
		"API key":     {mode: config.AuthModeMultiUser, store: &keyStore{lookupErr: context.Canceled}},
		"policies":    {mode: config.AuthModeVirtualKeys, store: &keyStore{virtualKey: &store.VirtualKey{ProjectID: "project"}, policyErr: context.Canceled}},
		"project key": {mode: config.AuthModeProject, projects: &projectIdentity{err: context.Canceled}},
	} {
		t.Run(name, func(t *testing.T) {
			var seen AuthContext
			ctx, hangUp := context.WithCancel(t.Context())
			hangUp()
			response := serve(fixture.router(&seen), authorized("/v1/models", "Bearer "+presentedKey).WithContext(ctx))
			assertErrorCode(t, response, 499, apierror.ClientDisconnected)
		})
	}
}

func TestAFailedKeyLookupIsLoggedOnce(t *testing.T) {
	var log bytes.Buffer
	fixture := authFixture{
		mode: config.AuthModeProject, projects: &projectIdentity{err: errors.New("connection refused")},
		logger: slog.New(slog.NewTextHandler(&log, nil)),
	}
	serve(fixture.router(new(AuthContext)), authorized("/v1/models", "Bearer "+presentedKey))
	if text := log.String(); strings.Count(text, "\n") != 1 || !strings.Contains(text, "connection refused") || strings.Contains(text, presentedKey) {
		t.Errorf("log = %s", text)
	}
}

func TestAuthNeedsABearerToken(t *testing.T) {
	for _, header := range []string{"", "Bearer", "Bearer ", "Bearer    ", "bearer x", "Basic eDp5", presentedKey} {
		var seen AuthContext
		engine := authFixture{mode: config.AuthModeStatic}.router(&seen)
		assertErrorCode(t, serve(engine, authorized("/v1/models", header)), http.StatusUnauthorized, "missing_api_key")
	}
}

func TestAuthNeedsRuntimeConfiguration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/v1/models", Auth(nil, nil, nil, nil, nil, nil), func(*gin.Context) { t.Error("the handler ran") })
	assertErrorCode(t, serve(engine, authorized("/v1/models", "")), http.StatusServiceUnavailable, "runtime_unavailable")
}

func TestAuthIdentifiesTheCaller(t *testing.T) {
	future := time.Now().Add(time.Hour)
	principal := identity.Principal{
		ID: "principal", OrganizationID: "organization", ProjectID: "project", CredentialID: "credential",
		Kind: identity.PrincipalServiceAccount, TokenSource: "api_key", Actions: []identity.Action{identity.ActionProjectRead},
	}
	for name, test := range map[string]struct {
		fixture authFixture
		want    func(AuthContext) bool
	}{
		"none": {authFixture{mode: config.AuthModeNone}, func(auth AuthContext) bool {
			return auth.KeyID == "anonymous" && auth.AllowsMCPBinding("any") && !auth.IsAdmin
		}},
		"static": {authFixture{mode: config.AuthModeStatic, adapt: func(cfg *config.Config) {
			cfg.Auth.StaticKeys = []config.StaticKeyConfig{{Name: "team", KeyHash: HashAPIKey(presentedKey), AllowedModels: []string{"openai/*"}, RateLimit: "5/min"}}
		}}, func(auth AuthContext) bool {
			return auth.KeyID == "team" && auth.KeyPrefix == "pres" && auth.RateLimit == "5/min" && !auth.AllowsModel("google/x") &&
				!auth.AllowsMCPBinding("any") && !auth.AllowsToolset("any")
		}},
		"multi-user": {authFixture{mode: config.AuthModeMultiUser, store: &keyStore{used: make(chan string, 1), apiKey: &store.APIKey{
			ID: "key", OwnerID: "owner", ExpiresAt: &future,
		}}}, func(auth AuthContext) bool {
			return auth.KeyID == "key" && auth.OwnerID == "owner" && auth.KeyPrefix == "pres" && !auth.IsAdmin && auth.AllowsModel("any/model") &&
				!auth.AllowsMCPBinding("any") && !auth.AllowsToolset("any")
		}},
		"multi-user, administrator": {authFixture{mode: config.AuthModeMultiUser, store: &keyStore{used: make(chan string, 1), apiKey: &store.APIKey{
			ID: "key", IsAdmin: true,
		}}}, func(auth AuthContext) bool {
			return auth.IsAdmin && auth.AllowsMCPBinding("any") && auth.AllowsToolset("any")
		}},
		"virtual keys": {authFixture{mode: config.AuthModeVirtualKeys, store: &keyStore{
			used:       make(chan string, 1),
			virtualKey: &store.VirtualKey{ID: "key", ProjectID: "project", KeyPrefix: "vk", AllowedToolsets: []string{"tools"}},
			policies:   []store.Policy{{AllowedModels: []string{"openai/*"}}, {AllowedModels: []string{"google/*", " "}, AllowedModalities: nil}},
		}}, func(auth AuthContext) bool {
			return auth.ProjectID == "project" && auth.VirtualKeyID == "key" && slices.Equal(auth.PolicyModels, []string{"openai/*", "google/*"}) &&
				auth.AllowsToolset("tools") && !auth.AllowsMCPBinding("any") && auth.AllowsModality(modality.ModalityVideo) && !auth.IsAdmin
		}},
		"virtual keys, limited": {authFixture{mode: config.AuthModeVirtualKeys, store: &keyStore{
			used: make(chan string, 1), virtualKey: &store.VirtualKey{AllowedModels: []string{"openai/*"}, AllowedModalities: []modality.Modality{modality.ModalityChat}},
		}}, func(auth AuthContext) bool {
			return auth.AllowsModality(modality.ModalityChat) && !auth.AllowsModality(modality.ModalityVideo) && !auth.AllowsModel("google/x")
		}},
		"project": {authFixture{mode: config.AuthModeProject, projects: &projectIdentity{used: make(chan string, 1), principal: principal}}, func(auth AuthContext) bool {
			return auth.ProjectID == "project" && auth.OrganizationID == "organization" && auth.KeyID == "credential" && !auth.IsAdmin &&
				slices.Equal(auth.Actions, principal.Actions)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var seen AuthContext
			response := serve(test.fixture.router(&seen), authorized("/v1/models", "Bearer "+presentedKey))
			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d: %s", response.Code, response.Body)
			}
			if seen.Mode != string(test.fixture.mode) || !test.want(seen) {
				t.Fatalf("caller = %+v", seen)
			}
		})
	}
}

// A log must not hold a whole key, however short it is.
func TestKeyPrefix(t *testing.T) {
	for key, want := range map[string]string{"": "", "abc": "", "password": "pa", "polaris-sk-live-0123456789": "polari", strings.Repeat("k", 64): "kkkkkkkk"} {
		if got := keyPrefix(key); got != want {
			t.Errorf("keyPrefix(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestAuthRecordsThatAKeyWasUsed(t *testing.T) {
	used := make(chan string, 1)
	for name, fixture := range map[string]authFixture{
		"api key":     {mode: config.AuthModeMultiUser, store: &keyStore{used: used, apiKey: &store.APIKey{ID: "id"}}},
		"virtual key": {mode: config.AuthModeVirtualKeys, store: &keyStore{used: used, virtualKey: &store.VirtualKey{ID: "id"}}},
		"project":     {mode: config.AuthModeProject, projects: &projectIdentity{used: used, principal: identity.Principal{ProjectID: "project", CredentialID: "id"}}},
	} {
		var seen AuthContext
		serve(fixture.router(&seen), authorized("/v1/models", "Bearer "+presentedKey))
		select {
		case id := <-used:
			if id != "id" {
				t.Errorf("%s: recorded %q", name, id)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: nothing recorded", name)
		}
	}
}

func TestAuthRemembersKeysButNotFailures(t *testing.T) {
	keys := &keyStore{used: make(chan string, 8), lookupErr: errors.New("connection refused"), virtualKey: &store.VirtualKey{ID: "key", ProjectID: "project"}}
	var seen AuthContext
	engine := authFixture{mode: config.AuthModeVirtualKeys, store: keys}.router(&seen)
	send := func() int { return serve(engine, authorized("/v1/models", "Bearer "+presentedKey)).Code }

	if code := send(); code != http.StatusServiceUnavailable {
		t.Fatalf("status without a store = %d", code)
	}
	keys.lookupErr, keys.policyErr = nil, errors.New("connection refused")
	if code := send(); code != http.StatusServiceUnavailable {
		t.Fatalf("status without readable policies = %d", code)
	}
	keys.policyErr = nil
	for range 3 {
		if code := send(); code != http.StatusNoContent {
			t.Fatalf("status after recovery = %d", code)
		}
	}
	if keys.lookups != 2 {
		t.Fatalf("key lookups = %d, want one that failed and one that is remembered", keys.lookups)
	}
}

// Before the first virtual key exists, only this key can create one.
func TestBootstrapAdminServesOnlyTheControlPlane(t *testing.T) {
	var seen AuthContext
	engine := authFixture{
		mode:  config.AuthModeVirtualKeys,
		adapt: func(cfg *config.Config) { cfg.Auth.BootstrapAdminKeyHash = " " + HashAPIKey(presentedKey) },
		store: &keyStore{lookupErr: store.ErrNotFound},
	}.router(&seen)

	if response := serve(engine, authorized("/v1/projects", "Bearer "+presentedKey)); response.Code != http.StatusNoContent || !seen.IsAdmin {
		t.Fatalf("control plane: status %d as %+v", response.Code, seen)
	}
	assertErrorCode(t, serve(engine, authorized("/v1/models", "Bearer "+presentedKey)), http.StatusUnauthorized, "invalid_api_key")
	assertErrorCode(t, serve(engine, authorized("/v1/projects", "Bearer other")), http.StatusUnauthorized, "invalid_api_key")
}
