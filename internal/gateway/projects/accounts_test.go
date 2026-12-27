package projects

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/durable/controlplane"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/identity"
)

func TestCreateServiceAccount(t *testing.T) {
	g := newGateway(t)
	body := `{"display_name":"  Checkout 界 ","roles":["b.role","a/role"],"actions":["interaction:create","embedding:create"]}`
	first := g.do("POST", "/v1/service-accounts", body)
	var created account
	if err := json.Unmarshal(first.Body.Bytes(), &created); err != nil || first.Code != 201 {
		t.Fatalf("answer = %d %s", first.Code, first.Body)
	}
	g.want(first, 201, `{"id":"`+created.ID+`","organization_id":"`+organization+`","project_id":"`+project+`","display_name":"Checkout 界",
		"roles":["a/role","b.role"],"actions":["embedding:create","interaction:create"],"version":1,"created_at":"`+created.CreatedAt.Format(time.RFC3339Nano)+`","revoked_at":null}`)
	if age := time.Since(created.CreatedAt); age < 0 || age > time.Minute || created.CreatedAt.Nanosecond()%1000 != 0 {
		t.Errorf("created_at = %v, which is not what the database stores", created.CreatedAt)
	}
	stored := g.db.account
	if stored.Principal.ID != created.ID || stored.Principal.Kind != identity.PrincipalServiceAccount || !stored.Principal.CreatedAt.Equal(created.CreatedAt) ||
		stored.Membership.PrincipalID != created.ID || stored.Membership.ProjectID != project || stored.Membership.OrganizationID != organization ||
		!slices.Equal(stored.Membership.Roles, created.Roles) || !slices.Equal(stored.Membership.Actions, created.Actions) {
		t.Errorf("stored = %+v", stored)
	}
	metadata := g.audited("service_account.created", "service_account", created.ID)
	if want := `{"actions":["embedding:create","interaction:create"],"display_name":"Checkout 界","roles":["a/role","b.role"]}`; indentless(metadata) != want {
		t.Errorf("metadata = %s", indentless(metadata))
	}

	// The same request again gets the same answer and changes nothing.
	again := g.do("POST", "/v1/service-accounts", body)
	if again.Code != 201 || again.Body.String() != first.Body.String() || again.Header().Get("Idempotency-Replayed") != "true" || len(g.db.calls) != 1 {
		t.Errorf("repeated request = %d %s after %v", again.Code, again.Body, g.db.calls)
	}
	g.refuses(g.do("POST", "/v1/service-accounts", `{"display_name":"other"}`), 409, "idempotency_key_reuse", "Idempotency-Key")
}

func indentless(value any) string {
	text, _ := json.Marshal(value)
	return string(text)
}

func TestServiceAccountsAreNotAdministratorsByDefault(t *testing.T) {
	g := newGateway(t)
	for _, body := range []string{`{"display_name":"worker"}`, `{"display_name":"worker","actions":null,"roles":null}`} {
		clear(g.db.answers)
		if response := g.do("POST", "/v1/service-accounts", body); response.Code != 201 || !strings.Contains(response.Body.String(), `"roles":[]`) {
			t.Fatalf("answer = %d %s", response.Code, response.Body)
		}
		actions := g.db.account.Membership.Actions
		if len(actions) != len(identity.AllActions())-1 || slices.Contains(actions, identity.ActionProjectAdmin) || !slices.IsSorted(actions) {
			t.Errorf("%s gives %v", body, actions)
		}
	}
}

func TestServiceAccountLimits(t *testing.T) {
	g := newGateway(t)
	// The longest request that is allowed still fits into the audit trail, which stores
	// '<' as six bytes.
	roles := make([]string, controlplane.MaxGrantItems)
	for index := range roles {
		roles[index] = fmt.Sprintf("r%02d%s", index, strings.Repeat("x", controlplane.MaxRoleChars-3))
	}
	request, _ := json.Marshal(map[string]any{"display_name": strings.Repeat("<", controlplane.MaxNameChars), "roles": roles, "actions": identity.AllActions()})
	if response := g.do("POST", "/v1/service-accounts", string(request)); response.Code != 201 {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	g.audited("service_account.created", "service_account", g.db.account.Principal.ID)

	clear(g.db.answers)
	if response := g.do("POST", "/v1/service-accounts", `{"display_name":"`+strings.Repeat("界", 200)+`"}`); response.Code != 201 {
		t.Fatalf("a name of 200 characters: %d %s", response.Code, response.Body)
	}
	clear(g.db.answers)
	calls := len(g.db.calls)

	many := `"r` + strings.Join(strings.Split(strings.Repeat("0", 33), ""), `x","r`) + `"`
	for body, want := range map[string][2]string{
		`{}`:                               {"invalid_display_name", "display_name"},
		`{"display_name":" \t "}`:          {"invalid_display_name", "display_name"},
		`{"display_name":"a\u0000b"}`:      {"invalid_display_name", "display_name"},
		`{"display_name":"a\nb"}`:          {"invalid_display_name", "display_name"},
		`{"display_name":"a\u0085b"}`:      {"invalid_display_name", "display_name"},
		`{"display_name":1}`:               {"invalid_json", "display_name"},
		`{"display_name":"a","role":"b"}`:  {"invalid_json", "role"},
		`["display_name"]`:                 {"invalid_json", ""},
		`{"display_name":"a","roles":"b"}`: {"invalid_json", "roles"},
		`{"display_name":"` + strings.Repeat("界", 201) + `"}`:                   {"invalid_display_name", "display_name"},
		`{"display_name":"a","roles":["b","b"]}`:                                {"duplicate_roles", "roles"},
		`{"display_name":"a","roles":[""]}`:                                     {"invalid_roles", "roles"},
		`{"display_name":"a","roles":[" b"]}`:                                   {"invalid_roles", "roles"},
		`{"display_name":"a","roles":["größe"]}`:                                {"invalid_roles", "roles"},
		`{"display_name":"a","roles":["` + strings.Repeat("r", 129) + `"]}`:     {"invalid_roles", "roles"},
		`{"display_name":"a","roles":[` + many + `]}`:                           {"too_many_roles", "roles"},
		`{"display_name":"a","actions":[]}`:                                     {"invalid_actions", "actions"},
		`{"display_name":"a","actions":["everything"]}`:                         {"invalid_actions", "actions"},
		`{"display_name":"a","actions":["file:read","file:read"]}`:              {"duplicate_actions", "actions"},
		`{"display_name":"a","actions":["project:admin"],"actions":["file:x"]}`: {"invalid_json", "actions"},
	} {
		g.refuses(g.do("POST", "/v1/service-accounts", body), 400, want[0], want[1])
	}
	if len(g.db.calls) != calls {
		t.Errorf("refused requests reached the database: %v", g.db.calls[calls:])
	}
}

func TestServiceAccountFailures(t *testing.T) {
	g := newGateway(t)
	g.failures("POST", "/v1/service-accounts", `{"display_name":"worker"}`, map[error]refusal{
		controlplane.ErrQuotaExceeded:   {409, "project_resource_quota_exceeded", ""},
		controlplane.ErrInactive:        {409, "resource_inactive", ""},
		controlplane.ErrNotFound:        {404, "resource_not_found", ""},
		controlplane.ErrConflict:        {409, "resource_conflict", ""},
		durableidempotency.ErrClaimLost: {409, "idempotency_in_progress", "Idempotency-Key"},
	})
	g.failures("GET", "/v1/service-accounts", "", map[error]refusal{})
	g.failures("DELETE", "/v1/service-accounts/"+worker, "", map[error]refusal{controlplane.ErrNotFound: {404, "resource_not_found", ""}})
}

func TestListServiceAccounts(t *testing.T) {
	g := newGateway(t)
	g.want(g.do("GET", "/v1/service-accounts", ""), 200, `{"object":"list","data":[],"has_more":false}`)
	if g.db.page.Limit != 50 || g.db.page.BeforeCreatedAt != nil {
		t.Errorf("first page = %+v", g.db.page)
	}

	created, revoked := time.Date(2026, 7, 11, 12, 0, 0, 123456000, time.UTC), time.Date(2026, 7, 12, 2, 0, 0, 0, time.FixedZone("", 7200))
	g.db.accounts = controlplane.ServiceAccountPage{
		Data: []controlplane.ServiceAccount{{
			Principal:  controlplane.PrincipalRecord{ID: worker, OrganizationID: organization, DisplayName: "worker", Version: 1, CreatedAt: created},
			Membership: controlplane.Membership{ProjectID: project, Version: 2, RevokedAt: &revoked},
		}},
		HasMore: true, NextCursor: &controlplane.PageCursor{CreatedAt: created, ID: worker},
	}
	response := g.do("GET", "/v1/service-accounts?limit=1", "")
	var answer struct {
		NextCursor string `json:"next_cursor"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &answer)
	g.want(response, 200, `{"object":"list","has_more":true,"next_cursor":"`+answer.NextCursor+`","data":[{"id":"`+worker+`","organization_id":"`+organization+`",
		"project_id":"`+project+`","display_name":"worker","roles":[],"actions":[],"version":2,"created_at":"2026-07-11T12:00:00.123456Z","revoked_at":"2026-07-12T00:00:00Z"}]}`)
	if response := g.do("GET", "/v1/service-accounts?limit=100&cursor="+answer.NextCursor, ""); response.Code != 200 {
		t.Fatalf("second page = %d %s", response.Code, response.Body)
	}
	if page := g.db.page; page.Limit != 100 || page.BeforeID != worker || page.BeforeCreatedAt == nil || !page.BeforeCreatedAt.Equal(created) {
		t.Errorf("second page = %+v", page)
	}
	g.refuses(g.do("GET", "/v1/service-accounts?limit=101", ""), 400, "invalid_limit", "limit")
	// The cursor of another list names an entry that cannot be compared with accounts.
	g.refuses(g.do("GET", "/v1/service-accounts?cursor="+nextCursor(&controlplane.PageCursor{CreatedAt: created, ID: workerKey}), ""), 400, "invalid_cursor", "cursor")
}

func TestRevokeServiceAccount(t *testing.T) {
	g := newGateway(t)
	if response := g.do("DELETE", "/v1/service-accounts/"+strings.ToUpper(worker), ""); response.Code != 204 || response.Body.Len() != 0 {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	if want := []string{"revoke account " + project + "/" + worker}; !slices.Equal(g.db.calls, want) {
		t.Errorf("calls = %v, want %v", g.db.calls, want)
	}
	if metadata := g.audited("service_account.revoked", "service_account", worker); len(metadata) != 0 {
		t.Errorf("metadata = %v", metadata)
	}
	// The database accepts every spelling of an ID, so all of them count as the caller's.
	for _, spelling := range []string{admin, strings.ToUpper(admin), "{" + admin + "}", "urn:uuid:" + admin, strings.ReplaceAll(admin, "-", "")} {
		g.refuses(g.do("DELETE", "/v1/service-accounts/"+spelling, ""), 400, "self_revocation_forbidden", "id")
	}
	for _, id := range []string{"worker", workerKey, "%00"} {
		g.refuses(g.do("DELETE", "/v1/service-accounts/"+id, ""), 400, "invalid_service_account_id", "id")
	}
	if len(g.db.calls) != 1 {
		t.Errorf("refused requests reached the database: %v", g.db.calls)
	}
}
