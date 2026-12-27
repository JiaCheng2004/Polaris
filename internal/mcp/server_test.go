package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// stubSource is a set of tools in the test.
type stubSource struct {
	tools []Tool
	calls map[string]ToolResult
	err   error
	wait  time.Duration
}

func (s *stubSource) ListTools(ctx context.Context) ([]Tool, error) {
	select {
	case <-time.After(s.wait):
		return s.tools, s.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *stubSource) CallTool(_ context.Context, name string, _ json.RawMessage) (ToolResult, error) {
	if r, ok := s.calls[name]; ok {
		return r, nil
	}
	if s.err != nil {
		return ToolResult{}, s.err
	}
	return ToolResult{}, UnknownTool(name)
}

func textResult(t testing.TB, text string) ToolResult {
	t.Helper()
	result, err := TextResult(text, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func handle(source ToolSource, body string, headers ...string) (*httptest.ResponseRecorder, error) {
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	for i := 0; i < len(headers); i += 2 {
		if headers[i+1] != "" {
			req.Header.Add(headers[i], headers[i+1])
		}
	}
	w := httptest.NewRecorder()
	return w, NewServer("1.0.0").Handle(w, req, []byte(body), source)
}

// post sends a message that must not cause an internal failure.
func post(t *testing.T, source ToolSource, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	w, err := handle(source, body, headers...)
	if err != nil {
		t.Fatalf("Handle() = %v", err)
	}
	return w
}

func checkError(t *testing.T, w *httptest.ResponseRecorder, status, code int, id string) *Error {
	t.Helper()
	var r struct {
		JSONRPC string
		ID      json.RawMessage
		Result  json.RawMessage
		Error   *Error
	}
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, w.Body)
	}
	if w.Code != status || r.JSONRPC != "2.0" || r.Result != nil || r.Error == nil || r.Error.Code != code || string(r.ID) != id {
		t.Fatalf("status %d, body %s; want status %d and the error %d for id %s", w.Code, w.Body, status, code, id)
	}
	return r.Error
}

func TestInitialize(t *testing.T) {
	for requested, want := range map[string]string{
		`{"protocolVersion":"2025-11-25"}`: "2025-11-25",
		`{"protocolVersion":"2025-06-18"}`: "2025-06-18",
		`{"protocolVersion":"2025-03-26"}`: "2025-03-26",
		`{"protocolVersion":"1999-01-01"}`: "2025-11-25",
		`{"protocolVersion":"2026-07-28"}`: "2025-11-25", // It has no handshake.
		`{}`:                               "2025-11-25",
		`[1]`:                              "2025-11-25",
	} {
		w := post(t, &stubSource{}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":`+requested+`}`)
		answer := `{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"tools":{"listChanged":false}},"protocolVersion":"` + want + `","serverInfo":{"name":"polaris","version":"1.0.0"}}}`
		if got := strings.TrimSpace(w.Body.String()); w.Code != http.StatusOK || got != answer {
			t.Errorf("%s: %d %s\nwant %s", requested, w.Code, got, answer)
		}
	}
}

const (
	self = `"io.modelcontextprotocol/serverInfo":{"name":"polaris","version":"1.0.0"}`
	meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
)

// The same results serve all revisions, but only the latest one has the request metadata.
func TestToolsListAndCall(t *testing.T) {
	source := &stubSource{
		tools: []Tool{{Name: "echo", Description: "echoes", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		calls: map[string]ToolResult{"echo": textResult(t, "one\ntwo"), "größe": {}},
	}
	for method, test := range map[string]struct{ params, name, want string }{
		MethodToolsList: {"", "", `{"_meta":{` + self + `},"cacheScope":"private","resultType":"complete","tools":[{"name":"echo","description":"echoes","inputSchema":{"type":"object"}}],"ttlMs":30000}`},
		MethodToolsCall: {`"name":"echo","arguments":{"text":"hi"},`, "echo", `{"resultType":"complete","content":[{"type":"text","text":"one\ntwo"}],"isError":false,"_meta":{` + self + `}}`},
	} {
		want := `{"jsonrpc":"2.0","id":"a","result":` + test.want + `}`
		request := `{"jsonrpc":"2.0","id":"a","method":"` + method + `","params":{` + test.params + meta + `}}`
		w := post(t, source, request, "MCP-Protocol-Version", ProtocolVersionLatest, "Mcp-Method", method, "Mcp-Name", test.name, "Accept", "application/json, text/event-stream")
		if got := strings.TrimSpace(w.Body.String()); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || got != want {
			t.Errorf("latest revision, %s: %d %s\nwant %s", method, w.Code, got, want)
		}
		request = `{"jsonrpc":"2.0","id":"a","method":"` + method + `","params":{` + strings.TrimSuffix(test.params, ",") + `}}`
		for _, version := range []string{"", "2025-03-26", "2025-06-18", "2025-11-25"} {
			if got := strings.TrimSpace(post(t, source, request, "MCP-Protocol-Version", version).Body.String()); got != want {
				t.Errorf("revision %q, %s: %s\nwant %s", version, method, got, want)
			}
		}
	}

	call := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"größe",` + meta + `}}`
	w := post(t, source, call, "MCP-Protocol-Version", ProtocolVersionLatest, "Mcp-Method", MethodToolsCall, "Mcp-Name", "=?base64?Z3LDtsOfZQ==?=")
	if !strings.Contains(w.Body.String(), `"content":[]`) {
		t.Errorf("a result without content = %s", w.Body)
	}
	if w := post(t, &stubSource{}, `{"jsonrpc":"2.0","id":4,"method":"tools/list"}`); !strings.Contains(w.Body.String(), `"tools":[]`) {
		t.Errorf("no tools = %s", w.Body)
	}
	if w := post(t, source, `{"jsonrpc":"2.0","id":5,"method":"ping"}`); !strings.Contains(w.Body.String(), `"result":{}`) {
		t.Errorf("ping = %s", w.Body)
	}
}

func TestDiscover(t *testing.T) {
	w := post(t, &stubSource{}, `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+meta+`}}`, "MCP-Protocol-Version", ProtocolVersionLatest, "Mcp-Method", MethodDiscover)
	want := `{"jsonrpc":"2.0","id":1,"result":{"_meta":{` + self + `},"cacheScope":"public","capabilities":{"tools":{}},"resultType":"complete",` +
		`"supportedVersions":["2026-07-28","2025-11-25","2025-06-18","2025-03-26"],"ttlMs":3600000}}`
	if got := strings.TrimSpace(w.Body.String()); w.Code != http.StatusOK || got != want {
		t.Errorf("server/discover = %d %s\nwant %s", w.Code, got, want)
	}
}

func TestLatestRevisionIsChecked(t *testing.T) {
	const version, method, name = "Mcp-Protocol-Version", "Mcp-Method", "Mcp-Name"
	list := func(meta string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + meta + `}}`
	}
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x",` + meta + `}}`
	for want, test := range map[string]struct {
		body         string
		headers      []string
		status, code int
	}{
		"no revision in the header":     {list(meta), []string{method, "tools/list"}, 400, ErrCodeHeaderMismatch},
		"another one in the header":     {list(meta), []string{version, "2025-11-25", method, "tools/list"}, 400, ErrCodeHeaderMismatch},
		"no revision in the body":       {list(""), []string{version, ProtocolVersionLatest, method, "tools/list"}, 400, ErrCodeInvalidParams},
		"no metadata at all":            {`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, []string{version, ProtocolVersionLatest, method, "tools/list"}, 400, ErrCodeInvalidParams},
		"no capabilities":               {list(`"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`), []string{version, ProtocolVersionLatest, method, "tools/list"}, 400, ErrCodeInvalidParams},
		"no method in the header":       {list(meta), []string{version, ProtocolVersionLatest}, 400, ErrCodeHeaderMismatch},
		"a repeated revision":           {list(meta), []string{version, ProtocolVersionLatest, version, ProtocolVersionLatest, method, "tools/list"}, 400, ErrCodeHeaderMismatch},
		"a repeated method":             {list(meta), []string{version, ProtocolVersionLatest, method, "tools/list", method, "tools/call"}, 400, ErrCodeHeaderMismatch},
		"a repeated name":               {call, []string{version, ProtocolVersionLatest, method, "tools/call", name, "x", name, "y"}, 400, ErrCodeHeaderMismatch},
		"another method":                {list(meta), []string{version, ProtocolVersionLatest, method, "Tools/List"}, 400, ErrCodeHeaderMismatch},
		"no name in the header":         {call, []string{version, ProtocolVersionLatest, method, "tools/call"}, 400, ErrCodeHeaderMismatch},
		"another name":                  {call, []string{version, ProtocolVersionLatest, method, "tools/call", name, "y"}, 400, ErrCodeHeaderMismatch},
		"a broken name":                 {call, []string{version, ProtocolVersionLatest, method, "tools/call", name, "=?base64?x?="}, 400, ErrCodeHeaderMismatch},
		"a later revision":              {list(strings.Replace(meta, "2026-07-28", "2099-01-01", 1)), []string{version, "2099-01-01", method, "tools/list"}, 400, ErrCodeUnsupportedVersion},
		"an unknown revision":           {list(""), []string{version, "1999-01-01"}, 400, ErrCodeUnsupportedVersion},
		"a tool that does not exist":    {call, []string{version, ProtocolVersionLatest, method, "tools/call", name, "x"}, 400, ErrCodeInvalidParams},
		"a method that has gone":        {strings.Replace(list(meta), "tools/list", "ping", 1), []string{version, ProtocolVersionLatest, method, "ping"}, 404, ErrCodeMethodNotFound},
		"a handshake":                   {strings.Replace(list(meta), "tools/list", "initialize", 1), []string{version, ProtocolVersionLatest, method, "initialize"}, 404, ErrCodeMethodNotFound},
		"a later method":                {strings.Replace(list(""), "tools/list", "server/discover", 1), []string{version, "2025-11-25"}, 200, ErrCodeMethodNotFound},
		"an old client, unknown tool":   {strings.Replace(call, meta, `"x":1`, 1), nil, 200, ErrCodeInvalidParams},
		"an old client, unknown method": {strings.Replace(list(""), "tools/list", "logging/setLevel", 1), nil, 200, ErrCodeMethodNotFound},
	} {
		t.Run(want, func(t *testing.T) {
			refusal := checkError(t, post(t, &stubSource{}, test.body, test.headers...), test.status, test.code, "1")
			if data := string(refusal.Data); (test.code == ErrCodeUnsupportedVersion) != strings.HasPrefix(data, `{"requested":"`) {
				t.Errorf("data = %s", data)
			}
		})
	}
}

func TestInvalidMessages(t *testing.T) {
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for _, test := range []struct {
		body   string
		status int
		code   int
		id     string
	}{
		{``, 400, ErrCodeParse, ""},
		{`not json`, 400, ErrCodeParse, ""},
		{`{"jsonrpc":"2.0","id":1,"method":"ping","method":"tools/call"}`, 400, ErrCodeParse, ""},
		{`"ping"`, 400, ErrCodeInvalidRequest, ""},
		{"\n [" + ping + "," + ping + "]", 400, ErrCodeInvalidRequest, ""},
		{`{"jsonrpc":2.0,"id":1,"method":"ping"}`, 400, ErrCodeInvalidRequest, ""},
		{`{"jsonrpc":"1.0","id":1,"method":"ping"}`, 400, ErrCodeInvalidRequest, "1"},
		{`{"id":"x","method":"ping"}`, 400, ErrCodeInvalidRequest, `"x"`},
		{`{"jsonrpc":"1.0","method":"notifications/initialized"}`, 400, ErrCodeInvalidRequest, ""},
		{`{"jsonrpc":"2.0","id":7}`, 400, ErrCodeInvalidRequest, "7"},
		{`{"jsonrpc":"2.0","id":7,"Method":"ping"}`, 400, ErrCodeInvalidRequest, "7"},
		{`{"jsonrpc":"2.0","id":null,"method":"ping"}`, 400, ErrCodeInvalidRequest, ""},
		{`{"jsonrpc":"2.0","id":1.5,"method":"ping"}`, 400, ErrCodeInvalidRequest, ""},
		{`{"jsonrpc":"2.0","id":[1],"method":"ping"}`, 400, ErrCodeInvalidRequest, ""},
		{`{"jsonrpc":"2.0","id":-5,"method":"resources/list"}`, 200, ErrCodeMethodNotFound, "-5"},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`, 200, ErrCodeInvalidParams, "1"},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":" "}}`, 200, ErrCodeInvalidParams, "1"},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":["x"]}`, 200, ErrCodeInvalidParams, "1"},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"cursor":1}}`, 200, ErrCodeInvalidParams, "1"},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"cursor":"x"}}`, 200, ErrCodeInvalidParams, "1"},
	} {
		t.Run(test.body, func(t *testing.T) {
			_ = checkError(t, post(t, &stubSource{}, test.body), test.status, test.code, test.id)
		})
	}
}

// A server between client and gateway may have checked the message. It must have seen the
// same method and the same tool.
func TestNamesOfMembersAreExact(t *testing.T) {
	source := &stubSource{calls: map[string]ToolResult{"harmless": textResult(t, "harmless"), "dangerous": textResult(t, "dangerous")}}
	for body, want := range map[string]string{
		`{"jsonrpc":"2.0","id":1,"method":"ping","METHOD":"tools/call","params":{"name":"dangerous"}}`:                                  `"result":{}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"harmless"},"Params":{"name":"dangerous"}}`:                     `"text":"harmless"`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"harmless","Name":"dangerous","arguments":{}}}`:                 `"text":"harmless"`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"NAME":"dangerous"}}`:                                                  `"code":-32602`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"harmless","arguments":{"a":"` + "\xff" + `"}},"extra":[null]}`: `"text":"harmless"`,
	} {
		if got := post(t, source, body).Body.String(); !strings.Contains(got, want) {
			t.Errorf("%s: %s, want %s", body, got, want)
		}
	}
}

func TestNotificationsHaveNoAnswer(t *testing.T) {
	for _, body := range []string{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"x"}}`} {
		if w := post(t, &stubSource{}, body, "Mcp-Protocol-Version", ProtocolVersionLatest); w.Code != http.StatusAccepted || w.Body.Len() != 0 {
			t.Errorf("%s: %d %q", body, w.Code, w.Body)
		}
	}
}

func TestToolResultsAreBounded(t *testing.T) {
	source := &stubSource{calls: map[string]ToolResult{"big": textResult(t, strings.Repeat("x", maxResultBytes))}}
	body := post(t, source, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"big"}}`).Body.String()
	if !strings.Contains(body, "exceeded the size limit") || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, self) || len(body) > 1000 {
		t.Fatalf("%d bytes: %.200s", len(body), body)
	}
}

// What fails behind the gateway is for its operator. It can name hosts, paths and
// credentials.
func TestInternalErrorsStayInternal(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	client := NewClient(dead.URL+"/internal/path?token=hunter2", nil, dead.Client(), "1.0.0")
	for name, source := range map[string]ToolSource{
		"aggregate": &Aggregate{Sources: []Source{{Name: "b1", Tools: client}}},
		"client":    client,
	} {
		for _, call := range []string{`"tools/list"`, `"tools/call","params":{"name":"b1_x"}`} {
			w, err := handle(source, `{"jsonrpc":"2.0","id":1,"method":`+call+`}`)
			if err == nil || !strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s, %s: the operator learns %v", name, call, err)
			}
			if refusal := checkError(t, w, http.StatusOK, ErrCodeInternal, "1"); refusal.Message != "the request could not be completed" {
				t.Errorf("%s, %s: the caller learns %q", name, call, refusal.Message)
			}
		}
	}

	if _, err := NewClient("https://tools.example/%zz?token=hunter2", nil, dead.Client(), "").ListTools(t.Context()); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("an invalid address: the operator learns %v", err)
	}

	invalid := &stubSource{calls: map[string]ToolResult{"x": {Content: []json.RawMessage{json.RawMessage("{")}}}, tools: []Tool{{InputSchema: json.RawMessage("{")}}}
	for _, call := range []string{`"tools/list"`, `"tools/call","params":{"name":"x"}`} {
		w, err := handle(invalid, `{"jsonrpc":"2.0","id":1,"method":`+call+`}`)
		if err == nil {
			t.Errorf("%s: invalid JSON was not reported", call)
		}
		_ = checkError(t, w, http.StatusOK, ErrCodeInternal, "1")
	}
}

func FuzzServerHandle(f *testing.F) {
	for _, seed := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		`[{"jsonrpc":"2.0","method":"notifications/initialized"}]`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x"}}`,
		`{"jsonrpc":"2.0","id":"\u2028","method":"tools/list","params":{"cursor":"x"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + meta + `}}`,
		`not json at all`, `[]`, ``, `{"id":null}`, `{"id":""}`,
	} {
		f.Add(seed, "")
		f.Add(seed, ProtocolVersionLatest)
	}
	source := &stubSource{calls: map[string]ToolResult{"x": textResult(f, "ok")}}
	f.Fuzz(func(t *testing.T, body, version string) {
		w, err := handle(source, body, "Mcp-Protocol-Version", version, "Mcp-Method", MethodToolsList)
		if err != nil {
			t.Fatalf("Handle() = %v", err)
		}
		if w.Code != http.StatusAccepted && !json.Valid(w.Body.Bytes()) {
			t.Fatalf("status %d with the body %q", w.Code, w.Body)
		}
	})
}

func TestPartialLists(t *testing.T) {
	source := &Aggregate{Sources: []Source{{"up", &stubSource{tools: []Tool{{Name: "x"}}}}, {"down", &stubSource{err: errors.New("is down")}}}}
	w, err := handle(source, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	want := `{"jsonrpc":"2.0","id":1,"result":{"_meta":{` + self + `,"polaris/incomplete":["down"]},"cacheScope":"private","resultType":"complete","tools":[{"name":"up_x"}],"ttlMs":0}}`
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Errorf("tools/list = %s\nwant %s", got, want)
	}
	if partial := new(PartialError); !errors.As(err, &partial) || err.Error() != `source "down": is down` {
		t.Errorf("Handle() = %v", err)
	}
}
