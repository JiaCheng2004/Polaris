package projects

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/durable/controlplane"
	"github.com/JiaCheng2004/Polaris/internal/identity"
)

// lookup finds the credential that a test created.
type lookup struct{ credential identity.APIKeyCredential }

func (l lookup) LookupAPIKey(_ context.Context, id string) (identity.APIKeyCredential, error) {
	if id != l.credential.ID {
		return identity.APIKeyCredential{}, identity.ErrCredentialNotFound
	}
	return l.credential, nil
}

func TestCreateAPIKey(t *testing.T) {
	g := newGateway(t)
	g.db.memberships = map[string]controlplane.Membership{worker: {
		Roles: []string{"writer", "reader"}, Actions: []identity.Action{identity.ActionInteract, identity.ActionEmbed},
	}}
	body := `{"name":" checkout ","principal_id":"` + strings.ToUpper(worker) + `","expires_at":"2099-10-01T02:00:00.123456789+02:00"}`
	response := g.do("POST", "/v1/api-keys", body)
	var created newKey
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || response.Code != 201 {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	g.want(response, 201, `{"id":"`+created.ID+`","name":"checkout","project_id":"`+project+`","principal_id":"`+worker+`","key":"`+created.Key+`","key_prefix":"`+created.KeyPrefix+`",
		"roles":["reader","writer"],"actions":["embedding:create","interaction:create"],"expires_at":"2099-10-01T00:00:00.123456Z"}`)
	if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Pragma") != "no-cache" {
		t.Errorf("a cache may keep the key: %v", response.Header())
	}

	// The key works, and only its hash is stored.
	stored := g.db.credential
	peppers, err := identity.NewPepperSet("2026", g.config.Auth.APIKeys.Peppers)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := identity.APIKeyAuthenticator{Store: lookup{stored}, Peppers: peppers}.Authenticate(context.Background(), created.Key)
	if err != nil || principal.ID != worker || principal.ProjectID != project || principal.OrganizationID != organization {
		t.Errorf("the key belongs to %+v, %v", principal, err)
	}
	secret := created.Key[strings.LastIndex(created.Key, "_")+1:]
	metadata := g.audited("api_key.created", "api_key", created.ID)
	kept := g.db.answers["key-1"].Record.Result
	for where, text := range map[string]string{"credential": indent(stored), "audit trail": indent(metadata), "stored answer": string(kept.Body)} {
		if strings.Contains(text, secret) {
			t.Errorf("the %s has the secret", where)
		}
	}
	if metadata["name"] != "checkout" || metadata["principal_id"] != worker || metadata["key_prefix"] != created.KeyPrefix || metadata["expires_at"] != "2099-10-01T00:00:00.123456Z" {
		t.Errorf("metadata = %v", metadata)
	}

	again := g.do("POST", "/v1/api-keys", body)
	if again.Code != 201 || again.Body.String() != response.Body.String() || again.Header().Get("Cache-Control") != "no-store" || again.Header().Get("Idempotency-Replayed") != "true" {
		t.Errorf("repeated request = %d %v %s", again.Code, again.Header(), again.Body)
	}
	if want := []string{"membership " + project + "/" + worker, "create key"}; !slices.Equal(g.db.calls, want) {
		t.Errorf("calls = %v, want %v", g.db.calls, want)
	}
}

func TestAPIKeyRestrictsItsAccount(t *testing.T) {
	g := newGateway(t)
	response := g.do("POST", "/v1/api-keys", `{"name":"k","principal_id":"`+worker+`","roles":["reader"],"actions":["file:write","file:read"]}`)
	if response.Code != 201 || !strings.Contains(response.Body.String(), `"expires_at":null`) {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	if got := g.db.credential; !slices.Equal(got.Roles, []string{"reader"}) || !slices.Equal(got.Actions, []identity.Action{identity.ActionFileRead, identity.ActionFileWrite}) || got.ExpiresAt != nil {
		t.Errorf("credential = %+v", got)
	}
	// The transaction compares the grants with those of the account; asking for them
	// before would only take time.
	if want := []string{"create key"}; !slices.Equal(g.db.calls, want) {
		t.Errorf("calls = %v, want %v", g.db.calls, want)
	}
}

// What a request does not say about a key comes from its account.
func TestAPIKeyInheritsWhatIsNotNamed(t *testing.T) {
	account := controlplane.Membership{Roles: []string{"writer"}, Actions: []identity.Action{identity.ActionInteract}}
	for request, want := range map[string]controlplane.Membership{
		`"roles":["reader"]`:      {Roles: []string{"reader"}, Actions: account.Actions},
		`"actions":["file:read"]`: {Roles: account.Roles, Actions: []identity.Action{identity.ActionFileRead}},
	} {
		g := newGateway(t)
		g.db.memberships = map[string]controlplane.Membership{worker: account}
		if response := g.do("POST", "/v1/api-keys", `{"name":"k","principal_id":"`+worker+`",`+request+`}`); response.Code != 201 {
			t.Fatalf("%s: %d %s", request, response.Code, response.Body)
		}
		if got := g.db.credential; !slices.Equal(got.Roles, want.Roles) || !slices.Equal(got.Actions, want.Actions) {
			t.Errorf("%s: the key has %v and %v, want %+v", request, got.Roles, got.Actions, want)
		}
	}
}

func TestAPIKeyRequestsRefused(t *testing.T) {
	g := newGateway(t)
	g.db.memberships = map[string]controlplane.Membership{worker: {Actions: []identity.Action{identity.ActionInteract}}}
	owner := `"principal_id":"` + worker + `"`
	for body, want := range map[string][2]string{
		`{` + owner + `}`:                                   {"invalid_name", "name"},
		`{"name":"\u0000",` + owner + `}`:                   {"invalid_name", "name"},
		`{"name":"k"}`:                                      {"invalid_principal_id", "principal_id"},
		`{"name":"k","principal_id":"worker"}`:              {"invalid_principal_id", "principal_id"},
		`{"name":"k",` + owner + `,"actions":[]}`:           {"invalid_actions", "actions"},
		`{"name":"k",` + owner + `,"roles":["a b"]}`:        {"invalid_roles", "roles"},
		`{"name":"k",` + owner + `,"expires_at":"soon"}`:    {"invalid_json", "expires_at"},
		`{"name":"k",` + owner + `,"project_id":"another"}`: {"invalid_json", "project_id"},
		`{"name":"k",` + owner + `,"expires_at":"` + time.Now().Add(-time.Second).Format(time.RFC3339) + `"}`: {"invalid_expiry", "expires_at"},
	} {
		g.refuses(g.do("POST", "/v1/api-keys", body), 400, want[0], want[1])
	}
	if len(g.db.calls) != 0 {
		t.Errorf("refused requests reached the database: %v", g.db.calls)
	}
	g.refuses(g.do("POST", "/v1/api-keys", `{"name":"k","principal_id":"`+admin+`"}`), 404, "resource_not_found", "")

	full := `{"name":"k",` + owner + `,"roles":["reader"],"actions":["file:read"]}`
	g.failures("POST", "/v1/api-keys", full, map[error]refusal{
		controlplane.ErrInvalidGrant:  {400, "invalid_grant", ""},
		controlplane.ErrInactive:      {409, "resource_inactive", ""},
		controlplane.ErrQuotaExceeded: {409, "project_resource_quota_exceeded", ""},
	})

	// A gateway without its pepper cannot create keys that work.
	g.config.Auth.APIKeys.ActivePepperID = "2027"
	g.refuses(g.do("POST", "/v1/api-keys", full), 500, "internal_error", "")
}

func TestListAPIKeys(t *testing.T) {
	g := newGateway(t)
	g.want(g.do("GET", "/v1/api-keys", ""), 200, `{"object":"list","data":[],"has_more":false}`)
	at := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	g.db.keys = controlplane.APIKeyPage{
		Data:    []controlplane.APIKeyMetadata{{ID: workerKey, Name: "k", ProjectID: project, PrincipalID: worker, KeyPrefix: "plr_local_" + workerKey, CreatedAt: at, RevokedAt: &at}},
		HasMore: true, NextCursor: &controlplane.PageCursor{CreatedAt: at, ID: workerKey},
	}
	cursor := nextCursor(g.db.keys.NextCursor)
	g.want(g.do("GET", "/v1/api-keys?include_revoked=true&limit=1", ""), 200, `{"object":"list","has_more":true,"next_cursor":"`+cursor+`","data":[{"id":"`+workerKey+`","name":"k",
		"project_id":"`+project+`","principal_id":"`+worker+`","key_prefix":"plr_local_`+workerKey+`","roles":[],"actions":[],
		"created_at":"2026-07-11T12:00:00Z","expires_at":null,"revoked_at":"2026-07-11T12:00:00Z","last_used_at":null}]}`)
	if response := g.do("GET", "/v1/api-keys?cursor="+cursor, ""); response.Code != 200 || g.db.page.BeforeID != workerKey {
		t.Errorf("second page = %d %+v", response.Code, g.db.page)
	}
	if want := []string{"keys " + project + " revoked=false", "keys " + project + " revoked=true", "keys " + project + " revoked=false"}; !slices.Equal(g.db.calls, want) {
		t.Errorf("calls = %v, want %v", g.db.calls, want)
	}
	g.refuses(g.do("GET", "/v1/api-keys?include_revoked=maybe", ""), 400, "invalid_include_revoked", "include_revoked")
	g.refuses(g.do("GET", "/v1/api-keys?limit=0", ""), 400, "invalid_limit", "limit")
	g.refuses(g.do("GET", "/v1/api-keys?cursor="+nextCursor(&controlplane.PageCursor{CreatedAt: at, ID: "a\x00b"}), ""), 400, "invalid_cursor", "cursor")
	g.failures("GET", "/v1/api-keys", "", map[error]refusal{})
}

func TestRevokeAPIKey(t *testing.T) {
	g := newGateway(t)
	if response := g.do("DELETE", "/v1/api-keys/"+workerKey, ""); response.Code != 204 {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	if want := []string{"revoke key " + project + "/" + workerKey}; !slices.Equal(g.db.calls, want) {
		t.Errorf("calls = %v, want %v", g.db.calls, want)
	}
	g.audited("api_key.revoked", "api_key", workerKey)
	g.refuses(g.do("DELETE", "/v1/api-keys/"+adminKey, ""), 400, "self_revocation_forbidden", "id")
	for _, id := range []string{"%00", strings.ToUpper(workerKey), workerKey + "x", worker} {
		g.refuses(g.do("DELETE", "/v1/api-keys/"+id, ""), 400, "invalid_api_key_id", "id")
	}
	g.db.events = nil
	g.failures("DELETE", "/v1/api-keys/"+workerKey, "", map[error]refusal{controlplane.ErrNotFound: {404, "resource_not_found", ""}})
}
