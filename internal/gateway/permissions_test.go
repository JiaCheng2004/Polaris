package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/gateway/projects"
	"github.com/JiaCheng2004/Polaris/internal/gateway/realtime"
	"github.com/JiaCheng2004/Polaris/internal/identity"
)

// permissions names what each production route asks for. "" stands for a route that is
// open to every principal, "public" for one that needs no API key.
var permissions = map[string]string{
	"GET /health":                      "public",
	"GET /ready":                       "public", // The production profile has it only on the private listener.
	"GET /metrics":                     "public", // like /ready
	"GET /v1/realtime/sessions/:id/ws": "public", // needs the secret of its session
	"GET /v1/audio/transcriptions/stream/:id/ws": "public", // like the other socket
	"GET /v1/auth/me":                      "",
	"GET /v1/models":                       "project:read",
	"GET /v1/model-capabilities":           "project:read",
	"GET /v1/usage":                        "project:read",
	"GET /v1/project":                      "project:read",
	"POST /v1/interactions":                "interaction:create",
	"POST /v1/chat/completions":            "interaction:create",
	"POST /v1/responses":                   "interaction:create",
	"POST /v1/messages":                    "interaction:create",
	"POST /v1/tokens/count":                "interaction:create",
	"POST /v1/embeddings":                  "embedding:create",
	"POST /v1/images/generations":          "media:create",
	"POST /v1/images/edits":                "media:create",
	"POST /v1/audio/speech":                "media:create",
	"POST /v1/audio/transcriptions":        "media:create",
	"POST /v1/videos":                      "media:create",
	"GET /v1/videos/:id":                   "media:create",
	"GET /v1/videos/:id/content":           "media:create",
	"DELETE /v1/videos/:id":                "media:create",
	"POST /v1/realtime/sessions":           "realtime:create",
	"POST /v1/audio/transcriptions/stream": "realtime:create",
	"POST /v1/files":                       "file:write",
	"DELETE /v1/files/:id":                 "file:write",
	"GET /v1/files":                        "file:read",
	"GET /v1/files/:id":                    "file:read",
	"GET /v1/files/:id/content":            "file:read",
	"POST /v1/admin/cache/purge":           "project:admin",
	"GET /v1/admin/usage":                  "project:admin",
	"GET /v1/admin/audit-events":           "project:admin",
	"POST /v1/service-accounts":            "project:admin",
	"GET /v1/service-accounts":             "project:admin",
	"DELETE /v1/service-accounts/:id":      "project:admin",
	"POST /v1/api-keys":                    "project:admin",
	"GET /v1/api-keys":                     "project:admin",
	"DELETE /v1/api-keys/:id":              "project:admin",
	"POST /v1/budgets":                     "project:admin",
	"GET /v1/budgets":                      "project:admin",
	"PATCH /v1/budgets/:id":                "project:admin",
	"DELETE /v1/budgets/:id":               "project:admin",
}

// permitted authenticates a principal that may do what its key says, separated by commas.
type permitted struct{ staticProjectAuthenticator }

func (permitted) Authenticate(_ context.Context, key string) (identity.Principal, error) {
	principal := testPrincipal
	principal.Actions = nil
	for action := range strings.SplitSeq(key, ",") {
		principal.Actions = append(principal.Actions, identity.Action(action))
	}
	return principal, nil
}

// untouchedBudgets fails a request that reserves money before its caller is known to be
// permitted: every call panics, and the answer is no refusal then.
type untouchedBudgets struct{ allBudgets }

type allBudgets interface {
	middleware.HardBudgetRepository
	projects.Budgets
	realtime.Budgets
}

func TestEveryRouteHasItsPermission(t *testing.T) {
	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeProject
	cfg.ControlPlane.Enabled = true
	cfg.Cache.RateLimit.Enabled = false
	engine := bareGateway(t, Dependencies{
		Config: cfg, Persistence: NewProductionPersistence(&productionOnlyStore{}), Durable: Durable{Authenticator: permitted{}, Budgets: untouchedBudgets{}},
	})
	// ask returns the code of the refusal, or nothing if the caller got past the permissions.
	ask := func(route, key string) string {
		method, path, _ := strings.Cut(strings.ReplaceAll(route, ":id", "unknown"), " ")
		request := httptest.NewRequest(method, path, strings.NewReader("{}"))
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set("Authorization", "Bearer "+key)
		}
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		var body struct{ Error struct{ Code string } }
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		if response.Code == http.StatusForbidden || response.Code == http.StatusUnauthorized {
			return cmp.Or(body.Error.Code, http.StatusText(response.Code))
		}
		return ""
	}

	var known []string
	for _, registered := range engine.Routes() {
		route := registered.Method + " " + registered.Path
		known = append(known, route)
		needed, listed := permissions[route]
		switch {
		case !listed:
			t.Errorf("%s: say in this test which permission it needs", route)
			continue
		case needed == "public":
			if code := ask(route, ""); code == "missing_api_key" {
				t.Errorf("%s: needs a key", route)
			}
			continue
		}
		if code := ask(route, ""); code != "missing_api_key" {
			t.Errorf("%s: without a key: %q", route, code)
		}
		for _, action := range identity.AllActions() {
			want := ""
			switch {
			case needed == "" || action == identity.ActionProjectAdmin || string(action) == needed:
			case needed == "project:admin":
				want = "admin_required"
			default:
				want = "action_not_allowed"
			}
			if code := ask(route, string(action)); code != want {
				t.Errorf("%s with %s: %q, want %q", route, action, code, want)
			}
		}
	}
	for route := range permissions {
		if !slices.Contains(known, route) {
			t.Errorf("%s does not exist", route)
		}
	}
}
