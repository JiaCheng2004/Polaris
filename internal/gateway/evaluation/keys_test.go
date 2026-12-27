package evaluation

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestVirtualKeys(t *testing.T) {
	g := newGateway(t, config.AuthModeVirtualKeys)
	id := g.project()
	minimal := document{"project_id": id, "name": "Worker"}
	g.vkeys.Set("cached", store.VirtualKey{})
	response := g.do(http.MethodPost, "/v1/virtual_keys", minimal)
	created := g.decode(response)
	secret := created["key"].(string)
	g.want(created, document{"project_id": id, "name": "Worker", "key_prefix": secret[:24], "allowed_models": []string{"*"}, "is_admin": false}, "id", "key", "created_at")
	if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Pragma") != "no-cache" {
		t.Errorf("headers = %v", response.Header())
	}
	stored, err := g.db.GetVirtualKeyByHash(t.Context(), middleware.HashAPIKey(secret))
	if err != nil || stored.ID != created["id"] || !strings.HasPrefix(secret, "polaris-sk-live-") || len(secret) != 64 {
		t.Errorf("key %s is stored as %+v, %v", secret, stored, err)
	}
	if _, cached := g.vkeys.Get("cached"); cached {
		t.Error("the authentication still remembers old keys")
	}

	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	full := document{
		"project_id": id, "name": "Everything", "rate_limit": "5/min", "is_admin": true, "expires_at": expires,
		"allowed_models": []string{"openai/*"}, "allowed_modalities": []string{"chat", "embed"},
		"allowed_toolsets": []string{"ts_1"}, "allowed_mcp_bindings": []string{"*"},
	}
	key := g.create("/v1/virtual_keys", full)
	g.want(key, with(full, "key_prefix", key["key"].(string)[:24]), "id", "key", "created_at")
	if all := g.list("/v1/virtual_keys?project_id=other"); len(all) != 0 {
		t.Errorf("keys of another project = %s", text(all))
	}
	if shown := text(g.list("/v1/virtual_keys")) + text(g.db.events); strings.Contains(shown, secret[24:]) {
		t.Errorf("a secret is shown: %s", shown)
	}

	path := "/v1/virtual_keys/" + key["id"].(string)
	if response := g.do(http.MethodDelete, path, nil); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Errorf("answer = %d %s", response.Code, response.Body)
	}
	if event := g.db.events[len(g.db.events)-1]; event.Kind != "virtual_key.revoked" || event.ResourceID != key["id"] || event.ProjectID != id {
		t.Errorf("event = %+v", event)
	}
	if active, all := g.list("/v1/virtual_keys"), g.list("/v1/virtual_keys?include_revoked=true"); len(active) != 1 || len(all) != 2 {
		t.Errorf("%d active keys of %d", len(active), len(all))
	}
	for _, unknown := range []string{"vk_unknown", "%00", "%20"} {
		g.refuses(g.do(http.MethodDelete, "/v1/virtual_keys/"+unknown, nil), http.StatusNotFound, "key_not_found", "id")
	}

	refusesKeys(g, "/v1/virtual_keys", minimal)
	refusesScopes(g, "/v1/virtual_keys", minimal)
	refusesProjects(g, "/v1/virtual_keys", minimal)
	g.refuses(g.do(http.MethodGet, "/v1/virtual_keys?project_id=%00", nil), http.StatusBadRequest, "invalid_project_id", "project_id")
	g.refuses(g.do(http.MethodGet, "/v1/virtual_keys?include_revoked=x", nil), http.StatusBadRequest, "invalid_include_revoked", "include_revoked")
}

func refusesKeys(g *gateway, path string, valid document) {
	g.t.Helper()
	for name, test := range map[string]struct {
		field string
		value any
		code  string
	}{
		"no name":      {"name", " ", "missing_name"},
		"rate limit":   {"rate_limit", "fast", "invalid_rate_limit"},
		"expired":      {"expires_at", "2020-01-01T00:00:00Z", "invalid_expires_at"},
		"after 9999":   {"expires_at", "9999-12-31T23:59:59-01:00", "invalid_expires_at"},
		"no time":      {"expires_at", "tomorrow", "invalid_json"},
		"wrong type":   {"is_admin", "yes", "invalid_json"},
		"empty model":  {"allowed_models", []string{"openai/*", ""}, "invalid_allowed_models"},
		"empty models": {"allowed_models", []string{}, "invalid_allowed_models"},
	} {
		g.t.Log(name)
		g.refuses(g.do(http.MethodPost, path, with(valid, test.field, test.value)), http.StatusBadRequest, test.code, test.field)
	}
}

func TestKeysOfUsers(t *testing.T) {
	g := newGateway(t, config.AuthModeMultiUser)
	g.keys.Set("cached", store.APIKey{})
	body := document{"name": "Laptop", "owner_id": "alice"}
	created := g.create("/v1/keys", body)
	want := document{
		"name": "Laptop", "owner_id": "alice", "key_prefix": created["key"].(string)[:24], "rate_limit": "60/min",
		"allowed_models": []string{"*"}, "is_admin": false, "expires_at": nil, "last_used_at": nil,
	}
	g.want(created, want, "id", "key", "created_at")
	if stored, err := g.db.GetAPIKeyByHash(t.Context(), middleware.HashAPIKey(created["key"].(string))); err != nil || stored.ID != created["id"] || !strings.HasPrefix(stored.ID, "key_") {
		t.Errorf("stored key = %+v, %v", stored, err)
	}
	if _, cached := g.keys.Get("cached"); cached {
		t.Error("the authentication still remembers old keys")
	}
	shared := g.create("/v1/keys", document{"name": "Shared", "rate_limit": "5/min", "is_admin": true})
	g.want(shared,
		document{"name": "Shared", "key_prefix": shared["key"].(string)[:24], "rate_limit": "5/min", "allowed_models": []string{"*"}, "is_admin": true, "expires_at": nil, "last_used_at": nil},
		"id", "key", "created_at")
	if own := g.list("/v1/keys?owner_id=alice"); len(own) != 1 || own[0]["id"] != created["id"] {
		t.Errorf("keys of alice = %s", text(own))
	}
	if len(g.list("/v1/projects")) != 0 {
		t.Error("the key of a user needs no project")
	}

	path := "/v1/keys/" + created["id"].(string)
	if response := g.do(http.MethodDelete, path, nil); response.Code != http.StatusNoContent {
		t.Errorf("answer = %d %s", response.Code, response.Body)
	}
	if event := g.db.events[len(g.db.events)-1]; event.Kind != "api_key.revoked" || event.ResourceID != created["id"] {
		t.Errorf("event = %+v", event)
	}
	if all := g.list("/v1/keys?include_revoked=true"); len(all) != 2 {
		t.Errorf("keys = %s", text(all))
	}
	refusesKeys(g, "/v1/keys", body)
	g.refuses(g.do(http.MethodPost, "/v1/keys", with(body, "owner_id", "a\x00")), http.StatusBadRequest, "invalid_owner_id", "owner_id")
	g.refuses(g.do(http.MethodGet, "/v1/keys?owner_id=%00", nil), http.StatusBadRequest, "invalid_owner_id", "owner_id")
	g.refuses(g.do(http.MethodGet, "/v1/keys?project_id=%00", nil), http.StatusBadRequest, "invalid_project_id", "project_id")
	g.refuses(g.do(http.MethodDelete, "/v1/keys/key_unknown", nil), http.StatusNotFound, "key_not_found", "id")

	g.db.broken = errors.New("disk full")
	g.refuses(g.do(http.MethodPost, "/v1/keys", body), http.StatusServiceUnavailable, "store_unavailable", "")
}

func TestKeysOfProjects(t *testing.T) {
	g := newGateway(t, config.AuthModeVirtualKeys)
	for name, owner := range map[string]document{
		"legacy-default": {}, "alice": {"owner_id": "alice"}, "search": {"project_id": "search", "owner_id": "alice"},
	} {
		owner["name"] = "Worker"
		created := g.create("/v1/keys", owner)
		if created["owner_id"] != name || !strings.HasPrefix(created["id"].(string), "vk_") {
			t.Errorf("key = %s, want one of %s", text(created), name)
		}
		if stored, err := g.db.GetProject(t.Context(), name); err != nil || stored.Description == "" {
			t.Errorf("project = %+v, %v", stored, err)
		}
	}
	g.create("/v1/keys", document{"name": "Second", "owner_id": "alice"})
	if own := g.list("/v1/keys?project_id=alice"); len(own) != 2 {
		t.Errorf("keys of alice = %s", text(own))
	}
	id := g.list("/v1/virtual_keys?project_id=search")[0]["id"].(string)
	if response := g.do(http.MethodDelete, "/v1/keys/"+id, nil); response.Code != http.StatusNoContent || len(g.list("/v1/keys?owner_id=search")) != 0 {
		t.Errorf("answer = %d %s", response.Code, response.Body)
	}

	g.db.raced = true
	g.create("/v1/keys", document{"name": "Race", "owner_id": "bob"})
	g.db.raced, g.db.broken = false, errors.New("disk full")
	for _, owner := range []string{"alice", "carol"} {
		g.refuses(g.do(http.MethodPost, "/v1/keys", document{"name": "Late", "owner_id": owner}), http.StatusServiceUnavailable, "store_unavailable", "")
	}
}

func TestWhoManagesKeys(t *testing.T) {
	for _, test := range []struct {
		mode  config.AuthMode
		admin bool
	}{{config.AuthModeStatic, true}, {config.AuthModeNone, true}, {config.AuthModeMultiUser, false}, {config.AuthModeVirtualKeys, false}} {
		g := newGateway(t, test.mode)
		g.auth.IsAdmin = test.admin
		for _, route := range [][2]string{{http.MethodPost, "/v1/keys"}, {http.MethodGet, "/v1/keys"}, {http.MethodDelete, "/v1/keys/key"}} {
			g.refuses(g.do(route[0], route[1], document{"name": "x"}), http.StatusForbidden, "admin_required", "")
		}
	}
}
