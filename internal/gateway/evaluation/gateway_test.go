package evaluation

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/sqlite"
	"github.com/JiaCheng2004/Polaris/internal/tooling"
	"github.com/gin-gonic/gin"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.ReleaseMode)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// gateway serves the evaluation control plane with a real database.
type gateway struct {
	t      *testing.T
	engine http.Handler
	config *config.Config
	auth   middleware.AuthContext // of every request
	db     *database
	keys   *middleware.APIKeyCache
	vkeys  *middleware.VirtualKeyCache
}

func newGateway(t *testing.T, mode config.AuthMode) *gateway {
	t.Helper()
	db, err := sqlite.New(config.StoreConfig{DSN: filepath.Join(t.TempDir(), "polaris.db"), MaxConnections: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Auth.Mode, cfg.Cache.RateLimit.Default = mode, "60/min"
	g := &gateway{
		t: t, config: &cfg, db: &database{Store: db}, auth: middleware.AuthContext{IsAdmin: true, KeyID: "admin"},
		keys: middleware.NewAPIKeyCache(time.Hour), vkeys: middleware.NewVirtualKeyCache(time.Hour),
	}
	// A closed logger stores each event at once.
	audit := store.NewAsyncAuditLogger(g.db, slog.Default(), store.LoggerConfig{})
	if err := audit.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := New(Deps{Runtime: gwruntime.NewHolder(&cfg, nil), Store: g.db, Tools: tooling.NewRegistry(), APIKeys: g.keys, VirtualKeys: g.vkeys, Audit: audit})
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		middleware.SetRequestID(c, "request")
		middleware.SetAuthContext(c, g.auth)
	})
	for route, handler := range map[string]httputil.Handler{
		"POST /v1/projects": h.CreateProject, "GET /v1/projects": h.ListProjects,
		"POST /v1/policies": h.CreatePolicy, "GET /v1/policies": h.ListPolicies,
		"POST /v1/budgets": h.CreateBudget, "GET /v1/budgets": h.ListBudgets,
		"POST /v1/virtual_keys": h.CreateVirtualKey, "GET /v1/virtual_keys": h.ListVirtualKeys, "DELETE /v1/virtual_keys/:id": h.RevokeVirtualKey,
		"POST /v1/keys": h.CreateKey, "GET /v1/keys": h.ListKeys, "DELETE /v1/keys/:id": h.RevokeKey,
		"POST /v1/tools": h.CreateTool, "GET /v1/tools": h.ListTools,
		"POST /v1/toolsets": h.CreateToolset, "GET /v1/toolsets": h.ListToolsets,
		"POST /v1/mcp/bindings": h.CreateMCPBinding, "GET /v1/mcp/bindings": h.ListMCPBindings,
	} {
		method, path, _ := strings.Cut(route, " ")
		engine.Handle(method, path, httputil.Handle(handler))
	}
	g.engine = contracttest.Handler(t, engine)
	return g
}

// database is a real one in which a test can make changes fail.
type database struct {
	*sqlite.Store
	broken error
	raced  bool // Another request creates each project first.
	events []store.AuditEvent
}

func (d *database) CreateProject(ctx context.Context, project store.Project) error {
	if d.raced {
		_ = d.Store.CreateProject(ctx, project)
	}
	if d.broken != nil {
		return d.broken
	}
	return d.Store.CreateProject(ctx, project)
}

func (d *database) CreateVirtualKey(ctx context.Context, key store.VirtualKey) error {
	if d.broken != nil {
		return d.broken
	}
	return d.Store.CreateVirtualKey(ctx, key)
}

func (d *database) CreateAPIKey(ctx context.Context, key store.APIKey) error {
	if d.broken != nil {
		return d.broken
	}
	return d.Store.CreateAPIKey(ctx, key)
}

func (d *database) LogAuditEventBatch(_ context.Context, events []store.AuditEvent) error {
	d.events = append(d.events, events...)
	return nil
}

type document = map[string]any

func (g *gateway) do(method, path string, body any) *httptest.ResponseRecorder {
	g.t.Helper()
	text, isText := body.(string)
	if !isText && body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			g.t.Fatal(err)
		}
		text = string(encoded)
	}
	response := httptest.NewRecorder()
	g.engine.ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader(text)))
	return response
}

func (g *gateway) decode(response *httptest.ResponseRecorder) document {
	g.t.Helper()
	var result document
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK {
		g.t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	return result
}

// create creates a resource and returns its document. The list must show the same, except
// for the secret of a key.
func (g *gateway) create(path string, body document) document {
	g.t.Helper()
	response := g.do(http.MethodPost, path, body)
	created := g.decode(response)
	if _, secret := created["key"]; secret && response.Header().Get("Cache-Control") != "no-store" {
		g.t.Errorf("POST %s: a cache may keep the new key: %v", path, response.Header())
	}
	listed := maps.Clone(created)
	delete(listed, "key")
	if all := g.list(path); !slices.ContainsFunc(all, func(one document) bool { return equal(one, listed) }) {
		g.t.Fatalf("POST %s = %s\nbut the list has %s", path, text(listed), text(all))
	}
	return created
}

func (g *gateway) list(path string) []document {
	g.t.Helper()
	page := g.decode(g.do(http.MethodGet, path, nil))
	entries, isList := page["data"].([]any)
	if page["object"] != "list" || !isList {
		g.t.Fatalf("GET %s = %s", path, text(page))
	}
	documents := make([]document, len(entries))
	for i, entry := range entries {
		documents[i] = entry.(document)
	}
	return documents
}

// want compares the members of a document, except those in the second list, which only
// have to be there.
func (g *gateway) want(got, want document, others ...string) {
	g.t.Helper()
	rest := maps.Clone(got)
	for _, name := range others {
		if _, ok := rest[name]; !ok {
			g.t.Errorf("%q is missing in %s", name, text(got))
		}
		delete(rest, name)
	}
	if !equal(rest, want) {
		g.t.Errorf("document = %s\nwant %s", text(rest), text(want))
	}
}

func (g *gateway) refuses(response *httptest.ResponseRecorder, status int, code, param string) {
	g.t.Helper()
	var answer struct {
		Error struct{ Code, Param, Message string }
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil ||
		response.Code != status || answer.Error.Code != code || answer.Error.Param != param || answer.Error.Message == "" {
		g.t.Errorf("answer = %d %s, want %d %s for %q", response.Code, response.Body, status, code, param)
	}
}

func text(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func equal(a, b any) bool { return text(a) == text(b) }

var project = document{"name": "Search"}

func (g *gateway) project() string {
	g.t.Helper()
	return g.create("/v1/projects", project)["id"].(string)
}

// with returns a copy of a document with one member changed.
func with(body document, name string, value any) document {
	changed := maps.Clone(body)
	changed[name] = value
	return changed
}

func TestDatabaseOutage(t *testing.T) {
	g := newGateway(t, config.AuthModeVirtualKeys)
	tool := g.create("/v1/tools", document{"name": "echo", "implementation": "echo"})["id"]
	_ = g.db.Close()
	for route, body := range map[string]any{
		"POST /v1/projects": project, "GET /v1/projects": nil,
		"POST /v1/policies": document{"project_id": "p", "name": "x"}, "GET /v1/policies": nil,
		"POST /v1/budgets": document{"project_id": "p", "name": "x", "mode": "hard", "limit_usd": 1}, "GET /v1/budgets": nil,
		"POST /v1/virtual_keys": document{"project_id": "p", "name": "x"}, "GET /v1/virtual_keys": nil, "DELETE /v1/virtual_keys/x": nil,
		"POST /v1/keys": document{"name": "x"}, "GET /v1/keys": nil, "DELETE /v1/keys/x": nil,
		"POST /v1/tools": document{"name": "x", "implementation": "echo"}, "GET /v1/tools": nil,
		"POST /v1/toolsets": document{"name": "x", "tool_ids": []any{tool}}, "GET /v1/toolsets": nil,
		"POST /v1/mcp/bindings": document{"name": "x", "kind": "local_toolset", "toolset_id": "ts"}, "GET /v1/mcp/bindings": nil,
	} {
		method, path, _ := strings.Cut(route, " ")
		t.Log(route)
		g.refuses(g.do(method, path, body), http.StatusServiceUnavailable, "store_unavailable", "")
	}
	if len(g.db.events) != 1 {
		t.Errorf("%d events, but only one change", len(g.db.events))
	}
}

func TestAudit(t *testing.T) {
	g := newGateway(t, config.AuthModeVirtualKeys)
	id := g.project()
	budget := g.create("/v1/budgets", document{"project_id": id, "name": "Limit", "mode": "soft", "limit_requests": 5})["id"]
	event := g.db.events[1]
	if event.Kind != "budget.created" || event.ResourceType != "budget" || event.ResourceID != budget || event.ProjectID != id ||
		event.ActorKeyID != "admin" || event.RequestID != "request" || event.CreatedAt.IsZero() {
		t.Errorf("event = %+v", event)
	}
	if want := `{"mode":"soft","name":"Limit","request_method":"POST","request_path":"/v1/budgets"}`; event.MetadataJSON != want {
		t.Errorf("metadata = %s\nwant %s", event.MetadataJSON, want)
	}
}
