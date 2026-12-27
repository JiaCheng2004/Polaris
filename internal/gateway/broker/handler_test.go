package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func unused(http.ResponseWriter, *http.Request) {}

func TestLocalToolset(t *testing.T) {
	g := newGateway(t, unused)
	const list = `"tools":[{"name":"Echo","description":"Repeats.","inputSchema":{"type":"object","properties":{}}},{"name":"broken","inputSchema":{"type":"object"}}]`
	if got := g.call("/mcp/local", "tools/list", "{}"); !strings.Contains(got, list) {
		t.Errorf("tools = %s\nwant %s", got, list)
	}
	if got := g.call("/mcp/local/", "initialize", `{}`); !strings.Contains(got, `"serverInfo":{"name":"polaris","version":"1.2.3"}`) {
		t.Errorf("initialize = %s", got)
	}
	for arguments, want := range map[string]string{
		`{"name":"echo","arguments":{"text":"hi"}}`: `"content":[{"type":"text","text":"hi"}],"structuredContent":{"text":"hi"},"isError":false`,
		`{"name":"echo","arguments":{}}`:            `"content":[{"type":"text","text":"the argument 'text' is required"}],"isError":true`,
		`{"name":"hidden","arguments":{}}`:          `"error":{"code":-32602,"message":"unknown tool: hidden"}`,
		`{"name":"broken","arguments":{}}`:          `"error":{"code":-32603,"message":"the request could not be completed"}`,
	} {
		if got := g.call("/mcp/local", "tools/call", arguments); !strings.Contains(got, want) {
			t.Errorf("%s = %s\nwant %s", arguments, got, want)
		}
	}
	if ok, failed := g.counted(`polaris_tool_invocations_total{operation="local_tool_call",status="ok"}`),
		g.counted(`polaris_tool_invocations_total{operation="local_tool_call",status="error"}`); ok != "1" || failed != "2" {
		t.Errorf("%s calls succeeded, %s failed", ok, failed)
	}
	if failed := g.counted(`polaris_mcp_requests_total{operation="mcp_binding",status="error"}`); failed != "1" {
		t.Errorf("%s requests failed", failed)
	}
	if want := (middleware.RequestOutcome{InterfaceFamily: "mcp", MCPBinding: "local", Toolset: "set"}); text(g.outcome) != text(want) {
		t.Errorf("outcome = %+v", g.outcome)
	}
	if response := g.send(http.MethodPost, "/mcp/local", `{"jsonrpc":"2.0","method":"notifications/initialized"}`); response.StatusCode != http.StatusAccepted {
		t.Errorf("a notification is answered with %d", response.StatusCode)
	}

	g.db.toolsets["set"] = []string{"echo", "gone"}
	if got := g.call("/mcp/local", "tools/list", "{}"); !strings.Contains(got, `"code":-32603`) {
		t.Errorf("a toolset with a tool that does not exist: %s", got)
	}
	g.db.toolsets = nil
	if got := g.call("/mcp/local", "tools/call", `{"name":"echo"}`); !strings.Contains(got, `"code":-32603`) {
		t.Errorf("a toolset that does not exist: %s", got)
	}
}

func TestMetadata(t *testing.T) {
	g := newGateway(t, unused)
	for path, want := range map[string]string{
		"/mcp":       `{"aggregate":true,"capabilities":{"tools":true},"protocol_version":"2026-07-28","transport":"streamable_http"}`,
		"/mcp/local": `{"binding_id":"local","capabilities":{"tools":true},"kind":"local_toolset","protocol_version":"2026-07-28","toolset_id":"set","transport":"streamable_http"}`,
	} {
		response := g.send(http.MethodGet, path, "")
		if got := g.read(response); response.StatusCode != http.StatusOK || got != want {
			t.Errorf("GET %s = %d %s", path, response.StatusCode, got)
		}
		// This is how an MCP client asks for a stream of messages.
		listen := g.send(http.MethodGet, path, "", "Accept", "text/event-stream")
		g.refuses(listen, http.StatusMethodNotAllowed, "method_not_allowed")
		if allow := listen.Header.Get("Allow"); allow != "GET, POST" {
			t.Errorf("Allow = %q", allow)
		}
	}
	g.refuses(g.send(http.MethodDelete, "/mcp/local", ""), http.StatusMethodNotAllowed, "method_not_allowed")
	g.refuses(g.send(http.MethodPost, "/mcp/local/rpc", "{}"), http.StatusNotFound, "binding_path_not_found")
	if response := g.send(http.MethodTrace, "/mcp/remote", ""); response.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("TRACE is answered with %d", response.StatusCode)
	}
}

// A client learns from an error in the format of the protocol how to go on.
func TestMessagesOfTheLatestRevision(t *testing.T) {
	const discover = `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":` +
		`{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	for path, operation := range map[string]string{"/mcp": "mcp_aggregate", "/mcp/local": "mcp_binding"} {
		g := newGateway(t, unused)
		for _, test := range []struct {
			body, revision, method string
			status                 int
			want                   string
		}{
			{discover, "2026-07-28", "server/discover", http.StatusOK, `"supportedVersions":["2026-07-28","2025-11-25","2025-06-18","2025-03-26"]`},
			{discover, "2026-07-28", "tools/list", http.StatusBadRequest, `{"jsonrpc":"2.0","id":1,"error":{"code":-32020,`},
			{discover, "", "server/discover", http.StatusBadRequest, `{"jsonrpc":"2.0","id":1,"error":{"code":-32020,`},
			{strings.Replace(discover, "server/discover", "initialize", 1), "2026-07-28", "initialize", http.StatusNotFound, `"code":-32601`},
			{ping, "1999-01-01", "", http.StatusBadRequest, `"code":-32022`},
			{"[" + ping + "]", "", "", http.StatusBadRequest, `{"jsonrpc":"2.0","error":{"code":-32600,`},
			{"{", "", "", http.StatusBadRequest, `{"jsonrpc":"2.0","error":{"code":-32700,`},
		} {
			response := g.send(http.MethodPost, path, test.body, "Mcp-Protocol-Version", test.revision, "Mcp-Method", test.method)
			if got := g.read(response); response.StatusCode != test.status || !strings.Contains(got, test.want) {
				t.Errorf("%s: %s = %d %s\nwant %d %s", path, test.body, response.StatusCode, got, test.status, test.want)
			}
		}
		if refused := g.counted(`polaris_mcp_requests_total{operation="` + operation + `",status="error"}`); refused != "6" {
			t.Errorf("%s: %s refusals are counted", path, refused)
		}
	}
}

func TestAccess(t *testing.T) {
	for name, test := range map[string]struct {
		change func(g *gateway)
		id     string
		status int
		code   string
		metric string
	}{
		"unknown binding":        {func(*gateway) {}, "other", 404, "binding_not_found", "error"},
		"impossible binding":     {func(*gateway) {}, "%00", 404, "binding_not_found", "error"},
		"no binding":             {func(*gateway) {}, "%20", 400, "missing_binding_id", "error"},
		"binding not allowed":    {func(g *gateway) { g.auth.AllowedMCPBindings = []string{"remote"} }, "local", 403, "mcp_binding_not_allowed", "forbidden"},
		"nor by the policy":      {func(g *gateway) { g.auth.PolicyMCPBindings = []string{"remote"} }, "local", 403, "mcp_binding_not_allowed", "forbidden"},
		"existence is not told":  {func(g *gateway) { g.auth.AllowedMCPBindings = nil }, "other", 403, "mcp_binding_not_allowed", "forbidden"},
		"toolset not allowed":    {func(g *gateway) { g.auth.AllowedToolsets = nil }, "local", 403, "toolset_not_allowed", "forbidden"},
		"disabled binding":       {func(g *gateway) { g.db.bindings[0].Enabled = false }, "local", 403, "binding_disabled", "forbidden"},
		"disabled remote":        {func(g *gateway) { g.db.bindings[1].Enabled = false }, "remote", 403, "binding_disabled", "forbidden"},
		"tools are switched off": {func(g *gateway) { g.config.Tools.Enabled = false }, "local", 404, "tools_disabled", "error"},
		"unknown kind":           {func(g *gateway) { g.db.bindings[0].Kind = "magic" }, "local", 500, "internal_error", "error"},
		"database outage":        {func(g *gateway) { g.db.err = errors.New("is down") }, "local", 503, "store_unavailable", "error"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, unused)
			test.change(g)
			g.refuses(g.send(http.MethodPost, "/mcp/"+test.id, `{"jsonrpc":"2.0","id":1,"method":"ping"}`), test.status, test.code)
			if count := g.counted(`polaris_mcp_requests_total{operation="mcp_binding",status="` + test.metric + `"}`); count != "1" {
				t.Errorf("%s requests are counted as %s", count, test.metric)
			}
		})
	}
}

func TestAggregate(t *testing.T) {
	const remoteTools = `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search"}]}}`
	lists := 0
	upstream := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer of-the-operator" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		lists++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(remoteTools))
	}
	const local = `{"name":"local_Echo","description":"Repeats.","inputSchema":{"type":"object","properties":{}}},{"name":"local_broken","inputSchema":{"type":"object"}}`
	const remote = `{"name":"remote_search","inputSchema":{"type":"object"}}`
	for name, test := range map[string]struct {
		change            func(g *gateway)
		tools, incomplete string
	}{
		"everything":              {func(*gateway) {}, local + "," + remote, ""},
		"only what is allowed":    {func(g *gateway) { g.auth.AllowedMCPBindings = []string{"remote"} }, remote, ""},
		"no toolset is allowed":   {func(g *gateway) { g.auth.AllowedToolsets = nil }, remote, ""},
		"no tools of the gateway": {func(g *gateway) { g.config.Tools.Enabled = false }, remote, ""},
		"a disabled binding":      {func(g *gateway) { g.db.bindings[1].Enabled = false }, local, ""},
		"an unknown kind":         {func(g *gateway) { g.db.bindings[1].Kind = "magic" }, local, ""},
		"a broken server":         {func(g *gateway) { g.db.bindings[1].HeadersJSON = "" }, local, `["remote"]`},
		"a broken toolset":        {func(g *gateway) { g.db.toolsets = nil }, remote, `["local"]`},
		"nothing":                 {func(g *gateway) { g.db.bindings = nil }, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			defer slog.SetDefault(previous)
			g := newGateway(t, upstream)
			test.change(g)
			var answer struct {
				Result struct {
					Meta  map[string]json.RawMessage `json:"_meta"`
					Tools json.RawMessage
				}
			}
			if err := json.Unmarshal([]byte(g.call("/mcp", "tools/list", "{}")), &answer); err != nil {
				t.Fatal(err)
			}
			if tools, incomplete := string(answer.Result.Tools), string(answer.Result.Meta["polaris/incomplete"]); tools != "["+test.tools+"]" || incomplete != test.incomplete {
				t.Errorf("tools = %s without those of %s\nwant %s without those of %s", tools, incomplete, test.tools, test.incomplete)
			}
			if err := <-g.ended; err != nil {
				t.Errorf("error = %v", err)
			}
			if warned := strings.Contains(log.String(), `level=WARN msg="mcp tools incomplete"`); warned != (test.incomplete != "") {
				t.Errorf("log = %s", &log)
			}
		})
	}

	g := newGateway(t, upstream)
	lists = 0
	g.call("/mcp", "tools/list", "{}")
	g.call("/mcp", "tools/list", "{}")
	if lists != 1 {
		t.Errorf("the server was asked %d times for its tools", lists)
	}
	if got := g.call("/mcp", "tools/call", `{"name":"local_echo","arguments":{"text":"hi"}}`); !strings.Contains(got, `"text":"hi"`) {
		t.Errorf("result = %s", got)
	}
	if want := (middleware.RequestOutcome{InterfaceFamily: "mcp", MCPBinding: "_aggregate"}); text(g.outcome) != text(want) {
		t.Errorf("outcome = %+v", g.outcome)
	}
	g.db.err = errors.New("is down")
	g.refuses(g.send(http.MethodPost, "/mcp", "{}"), http.StatusServiceUnavailable, "store_unavailable")
	if ok, failed := g.counted(`polaris_mcp_requests_total{operation="mcp_aggregate",status="ok"}`),
		g.counted(`polaris_mcp_requests_total{operation="mcp_aggregate",status="error"}`); ok != "3" || failed != "1" {
		t.Errorf("%s requests succeeded, %s failed", ok, failed)
	}
}

func TestHeadersOfABinding(t *testing.T) {
	for stored, want := range map[string]int{"": 0, "?": 0, "null": 0, `{"a":"b","c":"d"}`: 2} {
		if got := upstreamHeaders(store.MCPBinding{HeadersJSON: stored}); len(got) != want {
			t.Errorf("headers of %q = %v", stored, got)
		}
	}
}
