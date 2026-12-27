package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/tooling"
	"github.com/gin-gonic/gin"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.ReleaseMode)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// definitions is a database with bindings, toolsets and tools.
type definitions struct {
	err      error
	bindings []store.MCPBinding
	toolsets map[string][]string
	tools    map[string]store.ToolDefinition
}

func (d *definitions) ListMCPBindings(context.Context) ([]store.MCPBinding, error) {
	return d.bindings, d.err
}

func (d *definitions) GetMCPBinding(_ context.Context, id string) (*store.MCPBinding, error) {
	for _, binding := range d.bindings {
		if binding.ID == id {
			return &binding, d.err
		}
	}
	return found[store.MCPBinding](nil, false, d.err)
}

func (d *definitions) GetToolset(_ context.Context, id string) (*store.Toolset, error) {
	tools, ok := d.toolsets[id]
	return found(&store.Toolset{ID: id, ToolIDs: tools}, ok, d.err)
}

func (d *definitions) GetToolDefinition(_ context.Context, id string) (*store.ToolDefinition, error) {
	tool, ok := d.tools[id]
	return found(&tool, ok, d.err)
}

func found[Record any](record *Record, ok bool, err error) (*Record, error) {
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, store.ErrNotFound
	}
	return record, nil
}

// brokenTool fails without an answer.
type brokenTool struct{}

func (brokenTool) Execute(context.Context, json.RawMessage) (tooling.Result, error) { panic("boom") }
func (brokenTool) Schema() string                                                   { return "{}" }

// slowTool waits until nobody needs its answer.
type slowTool struct{ running chan struct{} }

func (t slowTool) Execute(ctx context.Context, _ json.RawMessage) (tooling.Result, error) {
	close(t.running)
	<-ctx.Done()
	return tooling.Result{}, ctx.Err()
}
func (slowTool) Schema() string { return "{}" }

type gateway struct {
	t        *testing.T
	config   *config.Config
	auth     middleware.AuthContext // of every request
	db       *definitions
	recorder *metrics.Recorder
	running  chan struct{} // closed when the slow tool runs
	outcome  middleware.RequestOutcome
	server   *httptest.Server
	ended    chan error // the last error of each request, or nil
}

// newGateway serves two bindings: "local" with some tools, and "remote", which is the
// given server.
func newGateway(t *testing.T, upstream http.HandlerFunc) *gateway {
	t.Helper()
	return newGatewayWithin(t, upstreamTimeout, upstream)
}

// newGatewayWithin gives the server this time to begin its answers.
func newGatewayWithin(t *testing.T, timeout time.Duration, upstream http.HandlerFunc) *gateway {
	t.Helper()
	remote := httptest.NewServer(upstream)
	t.Cleanup(remote.Close)
	cfg := config.Default()
	cfg.Tools.Enabled = true
	g := &gateway{
		t: t, config: &cfg, recorder: metrics.NewRecorder(), ended: make(chan error, 100), running: make(chan struct{}),
		auth: middleware.AuthContext{KeyID: "key", AllowedMCPBindings: []string{"*"}, AllowedToolsets: []string{"*"}},
		db: &definitions{
			bindings: []store.MCPBinding{
				{ID: "local", Kind: store.MCPBindingKindLocalToolset, ToolsetID: "set", Enabled: true},
				{ID: "remote", Kind: store.MCPBindingKindUpstreamProxy, UpstreamURL: remote.URL + "/mcp", HeadersJSON: `{"Authorization":"Bearer of-the-operator"}`, Enabled: true},
			},
			toolsets: map[string][]string{"set": {"echo", "broken", "hidden"}},
			tools: map[string]store.ToolDefinition{
				"echo":   {ID: "echo", Name: "Echo", Description: "Repeats.", Implementation: "echo", InputSchema: `{"type":"object","properties":{}}`, Enabled: true},
				"broken": {ID: "broken", Name: "broken", Implementation: "broken", InputSchema: "?", Enabled: true},
				"hidden": {ID: "hidden", Name: "hidden", Implementation: "echo", InputSchema: "{}"},
				"slow":   {ID: "slow", Name: "slow", Implementation: "slow", Enabled: true},
			},
		},
	}
	tools := tooling.NewRegistry()
	if err := errors.Join(tools.Register("broken", brokenTool{}), tools.Register("slow", slowTool{g.running})); err != nil {
		t.Fatal(err)
	}
	holder := gwruntime.NewHolder(&cfg, nil)
	h := newHandler(Deps{Runtime: holder, Store: g.db, Tools: tools, Metrics: g.recorder, Version: "1.2.3"}, timeout)
	engine := gin.New()
	engine.HandleMethodNotAllowed = true
	engine.Use(
		middleware.Runtime(holder),
		middleware.WriteTimeout(holder),
		func(c *gin.Context) {
			middleware.SetAuthContext(c, g.auth)
			defer func() {
				g.outcome, _ = middleware.GetRequestOutcome(c)
				var last error
				if count := len(c.Errors); count > 0 {
					last = c.Errors[count-1].Err
				}
				g.ended <- last
			}()
			c.Next()
		},
		middleware.ExecutionScope(reliability.NewManager(reliability.Config{}, nil)),
		middleware.BodyLimit(holder),
	)
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		if method != http.MethodDelete {
			engine.Handle(method, "/mcp", httputil.Handle(h.Aggregate))
		}
		engine.Handle(method, "/mcp/:binding_id", httputil.Handle(h.Binding))
		engine.Handle(method, "/mcp/:binding_id/*path", httputil.Handle(h.Binding))
	}
	g.server = httptest.NewServer(contracttest.Handler(t, engine))
	t.Cleanup(g.server.Close)
	return g
}

func (g *gateway) send(method, path, body string, headers ...string) *http.Response {
	g.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	g.t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, method, g.server.URL+path, strings.NewReader(body))
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response, err := g.server.Client().Do(request)
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

func (g *gateway) read(response *http.Response) string {
	g.t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		g.t.Fatal(err)
	}
	return string(body)
}

func (g *gateway) refuses(response *http.Response, status int, code string) {
	g.t.Helper()
	body := g.read(response)
	var answer struct {
		Error struct{ Code, Message string }
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || response.StatusCode != status || answer.Error.Code != code || answer.Error.Message == "" {
		g.t.Errorf("answer = %d %s, want %d %s", response.StatusCode, body, status, code)
	}
}

// call sends a JSON-RPC request and returns the answer to it.
func (g *gateway) call(path, method, params string) string {
	g.t.Helper()
	response := g.send(http.MethodPost, path, `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`)
	body := strings.TrimSpace(g.read(response))
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(body, `{"jsonrpc":"2.0","id":1,`) {
		g.t.Fatalf("answer = %d %s", response.StatusCode, body)
	}
	return body
}

// counted returns the value of a counter.
func (g *gateway) counted(line string) string {
	g.t.Helper()
	response := httptest.NewRecorder()
	g.recorder.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for text := range strings.Lines(response.Body.String()) {
		if value, ok := strings.CutPrefix(text, line+" "); ok {
			return strings.TrimSpace(value)
		}
	}
	return "0"
}
