package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution"
)

// received is a message that an upstream server has got.
type received struct {
	Header http.Header
	Body   string
	ID     json.RawMessage
	Method string
	Params struct {
		Cursor string
		Name   string
		Meta   json.RawMessage `json:"_meta"`
	}
}

// upstream is a server whose answers depend on the message. In them, "ID" stands for the id
// of the request.
type upstream struct {
	*Client

	mu       sync.Mutex
	messages []received
}

func (u *upstream) methods() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var methods []string
	for _, message := range u.messages {
		methods = append(methods, message.Header.Get("Mcp-Protocol-Version")+" "+message.Method)
	}
	return strings.Join(methods, ", ")
}

func newUpstream(t *testing.T, answer func(m received) (status int, body string)) *upstream {
	t.Helper()
	u := &upstream{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		message := received{Header: r.Header}
		raw, err := io.ReadAll(r.Body)
		if err == nil {
			err = json.Unmarshal(raw, &message)
		}
		if err != nil {
			t.Errorf("read request: %v", err)
		}
		message.Body = string(raw)
		u.mu.Lock()
		u.messages = append(u.messages, message)
		u.mu.Unlock()
		status, body := answer(message)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(body, "data:") {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, strings.ReplaceAll(body, "ID", string(message.ID)))
	}))
	t.Cleanup(server.Close)
	u.Client = NewClient(server.URL, nil, server.Client(), "1.0.0")
	return u
}

func result(raw string) string { return `{"jsonrpc":"2.0","id":ID,"result":` + raw + `}` }

func failure(code int, data string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":ID,"error":{"code":%d,"message":"no","data":%s}}`, code, data)
}

func always(body string) func(received) (int, string) {
	return func(received) (int, string) { return http.StatusOK, body }
}

const oneTool = `{"tools":[{"name":"x"}]}`

func TestClientRequests(t *testing.T) {
	u := newUpstream(t, func(m received) (int, string) {
		if m.Method == MethodToolsList {
			return http.StatusOK, result(`{"tools":[{"name":"größe"}]}`)
		}
		return http.StatusOK, result(`{"resultType":"complete","content":[]}`)
	})
	u.headers = map[string]string{"Authorization": "Bearer of-the-operator"}
	if _, err := u.CallTool(t.Context(), "größe", nil); err != nil {
		t.Fatal(err)
	}
	if got := u.methods(); got != "2026-07-28 tools/list, 2026-07-28 tools/call" {
		t.Fatalf("requests = %s", got)
	}
	const about = `"_meta":{"io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"polaris","version":"1.0.0"},"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`
	for i, want := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + about + `}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{` + about + `,"arguments":{},"name":"größe"}}`,
	} {
		message := u.messages[i]
		if message.Body != want {
			t.Errorf("message = %s\nwant %s", message.Body, want)
		}
		for name, want := range map[string]string{
			"Mcp-Method": message.Method, "Mcp-Name": []string{"", "=?base64?Z3LDtsOfZQ==?="}[i],
			"Authorization": "Bearer of-the-operator", "Accept": "application/json, text/event-stream", "Content-Type": "application/json",
		} {
			if got := message.Header.Get(name); got != want {
				t.Errorf("%s: header %s = %q, want %q", message.Method, name, got, want)
			}
		}
	}
}

func TestClientFindsTheRevisionOfAServer(t *testing.T) {
	old := func(status int, body string) func(received) (int, string) {
		return func(m received) (int, string) {
			if m.Header.Get("Mcp-Protocol-Version") == ProtocolVersionLatest {
				return status, body
			}
			if m.Params.Meta != nil || m.Header.Get("Mcp-Method") != "" || m.Header.Get("Mcp-Name") != "" {
				return http.StatusBadRequest, "not of this revision"
			}
			if m.Method == MethodToolsList {
				return http.StatusOK, result(oneTool)
			}
			return http.StatusOK, result(`{"content":[]}`)
		}
	}
	for name, test := range map[string]struct {
		answer func(received) (int, string)
		want   string // the requests for a call; without "tools/call" it fails
	}{
		"the latest":                      {old(http.StatusOK, result(oneTool)), "2026-07-28 tools/list, 2026-07-28 tools/call"},
		"an old server":                   {old(http.StatusBadRequest, "what?"), "2026-07-28 tools/list, 2025-06-18 tools/list, 2025-06-18 tools/call"},
		"an old server that explains":     {old(http.StatusBadRequest, failure(-32000, "null")), "2026-07-28 tools/list, 2025-06-18 tools/list, 2025-06-18 tools/call"},
		"one that lists its revisions":    {old(http.StatusBadRequest, failure(ErrCodeUnsupportedVersion, `{"supported":["2024-01-01","2025-03-26","2025-11-25"]}`)), "2026-07-28 tools/list, 2025-11-25 tools/list, 2025-11-25 tools/call"},
		"one with nothing in common":      {old(http.StatusBadRequest, failure(ErrCodeUnsupportedVersion, `{"supported":["2099-01-01"]}`)), "2026-07-28 tools/list"},
		"one that misses something":       {old(http.StatusBadRequest, failure(ErrCodeHeaderMismatch, "null")), "2026-07-28 tools/list"},
		"one that refuses the credential": {old(http.StatusUnauthorized, ""), "2026-07-28 tools/list"},
		"a broken one":                    {old(http.StatusInternalServerError, ""), "2026-07-28 tools/list"},
		"always the same refusal":         {func(received) (int, string) { return http.StatusBadRequest, "" }, "2026-07-28 tools/list, 2025-06-18 tools/list"},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUpstream(t, test.answer)
			_, err := u.CallTool(t.Context(), "x", nil)
			if got := u.methods(); got != test.want {
				t.Errorf("requests = %s\nwant %s", got, test.want)
			}
			if called := strings.Contains(test.want, "tools/call"); called != (err == nil) {
				t.Errorf("CallTool() = %v", err)
			}
		})
	}
}

// The tool may have done its work before the error.
func TestClientNeverRepeatsACall(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable} {
		u := newUpstream(t, func(m received) (int, string) {
			if m.Method == MethodToolsList {
				return http.StatusOK, result(oneTool)
			}
			return status, ""
		})
		if _, err := u.CallTool(t.Context(), "x", nil); err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) {
			t.Errorf("CallTool() = %v after status %d", err, status)
		}
		if got := u.methods(); strings.Count(got, "tools/call") != 1 {
			t.Errorf("status %d: requests = %s", status, got)
		}
	}
}

func TestArgumentsInHeaders(t *testing.T) {
	const schema = `{"type":"object","properties":{
		"region":{"type":"string","x-mcp-header":"Region"},"limit":{"type":"integer","x-mcp-header":"limit"},"dry":{"type":"boolean","x-mcp-header":"Dry-Run"},
		"note":{"type":"string","x-mcp-header":"Note"},"none":{"type":"string","x-mcp-header":"None"},"gone":{"type":"string","x-mcp-header":"Gone"},
		"half":{"type":"integer","x-mcp-header":"Half"},"huge":{"type":"integer","x-mcp-header":"Huge"},"list":{"type":"string","x-mcp-header":"List"},
		"where":{"type":"object","properties":{"zone":{"type":"string","x-mcp-header":"Zone"}}},"other":{"type":"object","properties":{"zone":{"type":"string","x-mcp-header":"Z2"}}},
		"plain":{"type":"string"},"any":true,"properties":{"type":"string","x-mcp-header":"Properties"},
		"items":{"type":"array","items":{"type":"object","properties":{"x-mcp-header":{"type":"string"}}}}},"additionalProperties":false}`
	u := newUpstream(t, func(m received) (int, string) {
		if m.Method == MethodToolsList {
			return http.StatusOK, result(`{"tools":[{"name":"other","inputSchema":{"properties":{"plain":{"type":"string","x-mcp-header":"Plain"}}}},{"name":"x","inputSchema":` + schema + `}]}`)
		}
		return http.StatusOK, result(`{"content":[]}`)
	})
	for _, test := range []struct{ arguments, want string }{
		{
			`{"region":"us-west1","limit": 4.2e1 ,"dry":false,"note":" padded ","none":null,"half":0.5,"huge":9007199254740992,"list":["x"],"where":{"zone":"größe"},"other":"x","plain":"secret","any":1,"properties":""}`,
			`{"Mcp-Param-Dry-Run":["false"],"Mcp-Param-Limit":["42"],"Mcp-Param-Note":["=?base64?IHBhZGRlZCA=?="],"Mcp-Param-Properties":[""],"Mcp-Param-Region":["us-west1"],"Mcp-Param-Zone":["=?base64?Z3LDtsOfZQ==?="]}`,
		},
		{`{"limit":-7}`, `{"Mcp-Param-Limit":["-7"]}`},
		{`{}`, `{}`},
		{`"no object"`, `{}`},
	} {
		if _, err := u.CallTool(t.Context(), "x", json.RawMessage(test.arguments)); err != nil {
			t.Fatal(err)
		}
		got := http.Header{}
		for name, values := range u.messages[len(u.messages)-1].Header {
			if strings.HasPrefix(name, "Mcp-Param-") {
				got[name] = values
			}
		}
		if got, _ := json.Marshal(got); string(got) != test.want {
			t.Errorf("headers = %s\nwant %s", got, test.want)
		}
	}
}

// A client must not use a tool if it cannot do what the server wants to see in headers.
func TestInputSchema(t *testing.T) {
	for schema, want := range map[string]string{ // nothing if it is refused
		``:                                  anyArguments,
		` null `:                            anyArguments,
		`{}`:                                anyArguments,
		"{ \n }":                            anyArguments,
		`{"type":"object"}`:                 anyArguments,
		`{"b":1,"a":2}`:                     `{"type":"object","b":1,"a":2}`,
		` { "b": 1 } `:                      `{"type":"object", "b": 1 }`,
		`{"b":{"type":"string"}}`:           `{"type":"object","b":{"type":"string"}}`,
		`{"b":1, "type": "object"}`:         `{"b":1, "type": "object"}`,
		`{"type":"string"}`:                 "",
		`{"type":["object"]}`:               "",
		`{"type":null}`:                     "",
		`{"type":"object","type":"string"}`: "",
		`true`:                              "",
		`"object"`:                          "",
		`[{"type":"object"}]`:               "",
		`{"type":"object"`:                  "",
	} {
		got, err := InputSchema(json.RawMessage(schema))
		refused := want == ""
		if refused {
			want = anyArguments
		}
		if string(got) != want || refused != (err != nil) || !json.Valid(got) {
			t.Errorf("InputSchema(%s) = %s, %v; want %s", schema, got, err, want)
		}
	}
}

// Many clients refuse a list in which one tool breaks the rules.
func TestUnusableToolsAreLeftOut(t *testing.T) {
	const valid = `{"name":"a","inputSchema":{"type":"object"}}`
	defer slog.SetDefault(slog.Default())
	for _, tool := range []string{
		`null`, `"text"`, `{}`, `{"name":""}`, `{"name":5}`, `{"name":"x","title":5}`,
		`{"name":"x","inputSchema":"text"}`, `{"name":"x","inputSchema":{"type":"string"}}`,
	} {
		var log bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		u := newUpstream(t, always(result(`{"tools":[`+tool+`,`+valid+`,`+tool+`]}`)))
		tools, err := u.ListTools(t.Context())
		if err != nil || len(tools) != 1 || tools[0].Name != "a" {
			t.Errorf("%s: tools = %+v, %v", tool, tools, err)
		}
		if warnings := strings.Count(log.String(), "left out"); warnings != 2 || strings.Count(log.String(), "server=127.0.0.1:") != 2 {
			t.Errorf("%s: %d warnings:\n%s", tool, warnings, &log)
		}
	}
}

func TestToolsWithInvalidAnnotations(t *testing.T) {
	for schema, valid := range map[string]bool{
		``:                       true,
		`{"type":"object"}`:      true,
		`{"properties":["a"]}`:   true,
		`{"properties":{"a":1}}`: true,
		`{"x-mcp-header":"A"}`:   false,
		`[{"x-mcp-header":"A"}]`: false,
		`{"properties":{"a":{"type":"string","x-mcp-header":"A"},"b":{"type":"string","x-mcp-header":"B"}}}`:                      true,
		`{"properties":{"a":{"type":"string","x-mcp-header":"A"},"b":{"type":"string","x-mcp-header":"a"}}}`:                      false,
		`{"properties":{"a":{"type":"string","x-mcp-header":"A"},"b":{"properties":{"c":{"type":"string","x-mcp-header":"a"}}}}}`: false,
		`{"properties":{"a":{"type":"string","x-mcp-header":""}}}`:                                                                false,
		`{"properties":{"a":{"type":"string","x-mcp-header":"A B"}}}`:                                                             false,
		`{"properties":{"a":{"type":"string","x-mcp-header":"A\r\nB"}}}`:                                                          false,
		`{"properties":{"a":{"type":"string","x-mcp-header":1}}}`:                                                                 false,
		`{"properties":{"a":{"type":"number","x-mcp-header":"A"}}}`:                                                               false,
		`{"properties":{"a":{"type":["string","null"],"x-mcp-header":"A"}}}`:                                                      false,
		`{"properties":{"a":{"x-mcp-header":"A"}}}`:                                                                               false,
		`{"properties":{"a":{"type":"array","items":{"type":"string","x-mcp-header":"A"}}}}`:                                      false,
		`{"properties":{"a":{"type":"array","items":{"properties":{"b":{"type":"string","x-mcp-header":"A"}}}}}}`:                 false,
		`{"oneOf":[{"properties":{"a":{"type":"string","x-mcp-header":"A"}}}]}`:                                                   false,
		`{"$defs":{"a":{"type":"string","x-mcp-header":"A"}},"properties":{"a":{"$ref":"#/$defs/a"}}}`:                            false,
	} {
		tool := `{"name":"x"}`
		if schema != "" {
			tool = `{"name":"x","inputSchema":` + schema + `}`
		}
		u := newUpstream(t, always(result(`{"tools":[`+tool+`,{"name":"y"}]}`)))
		tools, err := u.ListTools(t.Context())
		if err != nil || tools[len(tools)-1].Name != "y" || valid != (len(tools) == 2) {
			t.Errorf("%s: %+v, %v; want it to be valid: %v", schema, tools, err, valid)
		}
	}
}

func TestCopyHeaders(t *testing.T) {
	to := http.Header{"X-Own": {"1"}}
	CopyHeaders(to, http.Header{"Mcp-Method": {"x"}, "Mcp-Param-A": {"1"}, "Mcp-Of-The-Future": {"2"}, "Authorization": {"secret"}, "X-Mcp-Other": {"3"}})
	if got, _ := json.Marshal(to); string(got) != `{"Mcp-Method":["x"],"Mcp-Of-The-Future":["2"],"Mcp-Param-A":["1"],"X-Own":["1"]}` {
		t.Errorf("headers = %s", got)
	}
}

func TestHeaderEncoding(t *testing.T) {
	for text, want := range map[string]string{
		"us-west1": "us-west1", "": "", "a b\tc": "a b\tc", "=?base64?x": "=?base64?x",
		"Hello, 世界": "=?base64?SGVsbG8sIOS4lueVjA==?=", " padded ": "=?base64?IHBhZGRlZCA=?=",
		"line1\nline2": "=?base64?bGluZTEKbGluZTI=?=", "=?base64?literal?=": "=?base64?PT9iYXNlNjQ/bGl0ZXJhbD89?=",
	} {
		got := encodeHeader(text)
		if decoded, ok := decodeHeader(got); got != want || !ok || decoded != text {
			t.Errorf("%q is sent as %q and read as %q, want %q", text, got, decoded, want)
		}
	}
}

func TestNothingOfAnUpstreamToolIsLost(t *testing.T) {
	const (
		tool = `{"name":"NAME","title":"Delete","description":"d","icons":[{"src":"https://tools.example/x.png"}],"inputSchema":{"type":"object","maximum":12345678901234567890},` +
			`"outputSchema":{"type":"object"},"annotations":{"destructiveHint":true},"_meta":{"a/b":1}}`
		content = `"content":[{"type":"image","data":"QUJD","mimeType":"image/png"},{"type":"resource_link","uri":"file:///x","name":"x"}],"structuredContent":{"id":12345678901234567890},"isError":true`
	)
	u := newUpstream(t, func(m received) (int, string) {
		if m.Method == MethodToolsList {
			return http.StatusOK, result(`{"tools":[` + strings.Replace(tool, "NAME", "rm", 1) + `]}`)
		}
		return http.StatusOK, result(`{"_meta":{"c":2,"io.modelcontextprotocol/serverInfo":{"name":"internal-name"}},` + content + `}`)
	})
	source := &Aggregate{Sources: []Source{{Name: "b1", Tools: u}}}
	if w := post(t, source, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); !strings.Contains(w.Body.String(), `"tools":[`+strings.Replace(tool, "NAME", "b1_rm", 1)+`]`) {
		t.Errorf("tools/list = %s", w.Body)
	}
	want := `{"jsonrpc":"2.0","id":1,"result":{"resultType":"complete",` + content + `,"_meta":{"c":2,` + self + `}}}`
	if w := post(t, source, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"b1_rm"}}`); strings.TrimSpace(w.Body.String()) != want {
		t.Errorf("tools/call = %s\nwant %s", w.Body, want)
	}
}

func TestClientReadsTheAnswerToItsRequest(t *testing.T) {
	const answer = `{"jsonrpc":"2.0","id":ID,"result":{"tools":[{"name":"x"}]}}`
	for _, test := range []struct{ name, body, want string }{
		{"JSON", answer, ""},
		{"event", "event: message\ndata: " + answer + "\n\n", ""},
		{"event over several lines", "data: {\"jsonrpc\":\"2.0\",\ndata: \"id\":ID,\"result\":{\"tools\":[{\"name\":\"x\"}]}}\n\n", ""},
		{"other messages first", ": hello\n\nevent: ping\ndata: x\n\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n" +
			"data: {\"jsonrpc\":\"2.0\",\"id\":ID,\"method\":\"ping\"}\n\ndata: " + answer + "\n\n", ""},
		{"an empty event first", "id: 1\ndata: \n\ndata: " + answer + "\n\n", ""}, // so that the stream can be resumed
		{"messages afterwards", "data: " + answer + "\n\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"x\"}\n\n", ""},

		{"other id", strings.Replace(answer, "ID", "99", 1), "another request"},
		{"id as text", strings.Replace(answer, "ID", `"ID"`, 1), "another request"},
		{"no id", `{"jsonrpc":"2.0","result":{}}`, "another request"},
		{"other version", strings.Replace(answer, "2.0", "1.0", 1), "not JSON-RPC 2.0"},
		{"no result", `{"jsonrpc":"2.0","id":ID}`, "no result"},
		{"result of another kind", result(`"ok"`), "no result"},
		{"tools of another kind", result(`{"tools":"x"}`), "decode tools/list"},
		{"not JSON", "<html>", "decode response"},
		{"empty", "", "decode response"},
		{"event for another id", "data: " + strings.Replace(answer, "ID", "99", 1) + "\n\n", "another request"},
		{"no answer", "data: {\"jsonrpc\":\"2.0\",\"method\":\"x\"}\n\n", "without an answer"},
		{"too large", strings.Repeat(" ", maxResponseBytes) + answer, "exceeds"},
		{"too large event", "data: " + strings.Repeat(" ", maxResponseBytes) + answer + "\n\n", "without an answer"},
		{"error", failure(ErrCodeInvalidParams, "1"), "jsonrpc error -32602: no"},
		{"error without an id", `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"what"}}`, "jsonrpc error -32600: what"},
		{"error that does not mention an id", `{"jsonrpc":"2.0","error":{"code":-32600,"message":"what"}}`, "jsonrpc error -32600: what"},
		{"error for another id", `{"jsonrpc":"2.0","id":99,"error":{"code":-32600,"message":"what"}}`, "another request"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tools, err := newUpstream(t, always(test.body)).ListTools(t.Context())
			if test.want == "" && (err != nil || len(tools) != 1 || tools[0].Name != "x") {
				t.Fatalf("ListTools() = %+v, %v", tools, err)
			}
			if test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

// The answer counts when it is there, even if the server keeps the stream open.
func TestClientDoesNotWaitForTheEndOfTheStream(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n\n")
		_ = http.NewResponseController(w).Flush()
		<-release
	}))
	defer server.Close()
	defer close(release)
	if _, err := NewClient(server.URL, nil, server.Client(), "").ListTools(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// An error of the upstream server about the call is for the caller, who can correct the
// arguments. One about the exchange between Polaris and the server is not.
func TestErrorsOfAnUpstreamServer(t *testing.T) {
	for name, test := range map[string]struct {
		status, code int
		forCaller    bool
	}{
		"in a result":                {http.StatusOK, ErrCodeInvalidParams, true},
		"with a status":              {http.StatusBadRequest, ErrCodeInvalidParams, true},
		"of the server":              {http.StatusInternalServerError, -32001, true},
		"about the credentials":      {http.StatusUnauthorized, -32001, false},
		"about the permission":       {http.StatusForbidden, -32001, false},
		"about the revision":         {http.StatusBadRequest, ErrCodeUnsupportedVersion, false},
		"about a missing header":     {http.StatusBadRequest, ErrCodeHeaderMismatch, false},
		"that wants more of Polaris": {http.StatusOK, -32021, false},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUpstream(t, func(m received) (int, string) {
				if m.Method == MethodToolsList {
					return http.StatusOK, result(oneTool)
				}
				return test.status, failure(test.code, `{"city":"x"}`)
			})
			w, err := handle(&Aggregate{Sources: []Source{{Name: "b1", Tools: u}}}, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"b1_x"}}`)
			if !test.forCaller {
				_ = checkError(t, w, http.StatusOK, ErrCodeInternal, "1")
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("status %d: jsonrpc error %d", test.status, test.code)) {
					t.Errorf("the operator learns %v", err)
				}
				return
			}
			if refusal := checkError(t, w, http.StatusOK, test.code, "1"); err != nil || refusal.Message != "no" || string(refusal.Data) != `{"city":"x"}` {
				t.Errorf("answer = %s, %v", w.Body, err)
			}
		})
	}
}

// Polaris cannot ask the user for what the server wants to know.
func TestUnfinishedResults(t *testing.T) {
	u := newUpstream(t, func(m received) (int, string) {
		if m.Method == MethodToolsList {
			return http.StatusOK, result(oneTool)
		}
		return http.StatusOK, result(`{"resultType":"input_required","inputRequests":{}}`)
	})
	if _, err := u.CallTool(t.Context(), "x", nil); err == nil || !strings.Contains(err.Error(), `"input_required"`) {
		t.Errorf("CallTool() = %v", err)
	}
}

// A redirect would take the credentials of the operator to another place.
func TestClientDoesNotFollowRedirects(t *testing.T) {
	var followed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			followed.Store(true)
			return
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	following := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	_, err := NewClient(server.URL, nil, following, "").ListTools(t.Context())
	if err == nil || !strings.Contains(err.Error(), "status 307") || followed.Load() {
		t.Fatalf("error = %v, followed = %v", err, followed.Load())
	}
}

func TestClientReadsAllPagesOnce(t *testing.T) {
	broken := atomic.Bool{}
	broken.Store(true)
	u := newUpstream(t, func(m received) (int, string) {
		switch m.Params.Cursor {
		case "":
			return http.StatusOK, result(`{"tools":[{"name":"a"}],"nextCursor":"p2"}`)
		case "p2":
			return http.StatusOK, result(`{"tools":[{"name":"b"}],"nextCursor":"p3"}`)
		}
		if broken.Load() {
			return http.StatusBadRequest, ""
		}
		return http.StatusOK, result(`{"tools":[{"name":"c"}]}`)
	})
	names := func() string {
		tools, err := u.ListTools(t.Context())
		var names []string
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		if err != nil {
			names = append(names, "and an error")
		}
		return strings.Join(names, " ")
	}
	if got := names(); got != "a b and an error" || len(u.messages) != 3 {
		t.Errorf("tools = %s after %d requests", got, len(u.messages))
	}
	broken.Store(false)
	for range 3 {
		if got := names(); got != "a b c" || len(u.messages) != 6 {
			t.Errorf("tools = %s after %d requests", got, len(u.messages))
		}
	}

	endless := newUpstream(t, func(m received) (int, string) {
		return http.StatusOK, result(`{"tools":[{"name":"x` + m.Params.Cursor + `"}],"nextCursor":"` + m.Params.Cursor + `1"}`)
	})
	if tools, err := endless.ListTools(t.Context()); len(tools) != maxListPages || err == nil || len(endless.messages) != maxListPages {
		t.Fatalf("%d tools, %v after %d requests", len(tools), err, len(endless.messages))
	}
}

// serverOf is a server without a network that speaks only some revisions, for tests that
// have a clock of their own. Each answer takes a second.
type serverOf struct {
	mu       sync.Mutex
	versions []string
	broken   bool     // tools/list fails
	away     bool     // nothing answers
	requests []string // revision and method
}

func (s *serverOf) RoundTrip(r *http.Request) (*http.Response, error) {
	time.Sleep(time.Second)
	s.mu.Lock()
	defer s.mu.Unlock()
	var message received
	if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
		return nil, err
	}
	version := r.Header.Get(versionHeader)
	s.requests = append(s.requests, version+" "+message.Method)
	if s.away {
		return nil, errors.New("connection refused")
	}
	status, body := http.StatusOK, result(`{"tools":[{"name":"x"}],"content":[]}`)
	switch supported, _ := json.Marshal(s.versions); {
	case !slices.Contains(s.versions, version):
		status, body = http.StatusBadRequest, failure(ErrCodeUnsupportedVersion, `{"supported":`+string(supported)+`}`)
	case s.broken && message.Method == MethodToolsList:
		status, body = http.StatusInternalServerError, ""
	}
	body = strings.ReplaceAll(body, "ID", string(message.ID))
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (s *serverOf) asked() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	requests := strings.Join(s.requests, ", ")
	s.requests = nil
	return requests
}

func TestManyCallersWithAnOldList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := &serverOf{versions: []string{versionFallback}}
		client := NewClient("https://tools.example/mcp", nil, &http.Client{Transport: server}, "")
		call := func(ctx context.Context) error {
			_, err := client.CallTool(ctx, "x", nil)
			return err
		}
		if err := call(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := server.asked(), "2026-07-28 tools/list, 2025-06-18 tools/list, 2025-06-18 tools/call"; got != want {
			t.Errorf("requests = %s, want %s", got, want)
		}

		time.Sleep(listTTL)
		// The first of them leaves before the list is there.
		impatient, leave := context.WithTimeout(t.Context(), time.Second/2)
		defer leave()
		var group sync.WaitGroup
		group.Go(func() {
			if err := call(impatient); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("the impatient caller got %v", err)
			}
		})
		synctest.Wait()
		for range 20 {
			group.Go(func() {
				// One network call is enough for them.
				ctx, cancel := execution.WithScope(t.Context(), 1, time.Minute, time.Minute)
				defer cancel()
				if err := call(ctx); err != nil || execution.Attempts(ctx) != 1 {
					t.Errorf("call = %v after %d attempts", err, execution.Attempts(ctx))
				}
			})
		}
		group.Wait()
		if got, want := server.asked(), "2025-06-18 tools/list"+strings.Repeat(", 2025-06-18 tools/call", 20); got != want {
			t.Errorf("requests = %s\nwant %s", got, want)
		}

		// Nobody learns anything about the revision from a server that is away.
		time.Sleep(listTTL)
		server.away = true
		if err := call(t.Context()); err == nil {
			t.Error("the call succeeded without a server")
		}
		if got, want := server.asked(), "2025-06-18 tools/list, 2025-06-18 tools/call"; got != want {
			t.Errorf("requests = %s, want %s", got, want)
		}
		server.away = false

		// The server is replaced by a newer one.
		time.Sleep(listTTL)
		server.versions = []string{ProtocolVersionLatest}
		if err := call(t.Context()); err != nil {
			t.Error(err)
		}
		if got, want := server.asked(), "2025-06-18 tools/list, 2026-07-28 tools/list, 2026-07-28 tools/call"; got != want {
			t.Errorf("requests = %s, want %s", got, want)
		}

		// It can execute its tools although it cannot list them.
		time.Sleep(listTTL)
		server.broken = true
		if err := call(t.Context()); err != nil {
			t.Error(err)
		}
		if _, err := client.ListTools(t.Context()); err == nil {
			t.Error("the list is older than the client says")
		}
		if got, want := server.asked(), "2026-07-28 tools/list, 2026-07-28 tools/call, 2026-07-28 tools/list"; got != want {
			t.Errorf("requests = %s, want %s", got, want)
		}
	})
}

func TestClientIsSafeForConcurrentUse(t *testing.T) {
	u := newUpstream(t, always(result(`{"tools":[{"name":"x"}],"content":[]}`)))
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() {
			if _, err := u.CallTool(t.Context(), "x", nil); err != nil {
				t.Errorf("CallTool() = %v", err)
			}
		})
	}
	group.Wait()
	ids := map[string]bool{}
	for _, message := range u.messages {
		ids[string(message.ID)] = true
	}
	if len(ids) != len(u.messages) {
		t.Fatalf("%d requests have %d ids", len(u.messages), len(ids))
	}
}

func TestAggregate(t *testing.T) {
	local := &stubSource{tools: []Tool{{Name: "echo"}}, calls: map[string]ToolResult{"echo": textResult(t, "local"), "_odd": textResult(t, "odd")}}
	remote := &stubSource{tools: []Tool{{Name: "search"}}, calls: map[string]ToolResult{"search": textResult(t, "remote"), "a_b": textResult(t, "nested")}}
	aggregate := &Aggregate{Sources: []Source{{"mcp_1", local}, {"mcp_2", remote}}}

	tools, err := aggregate.ListTools(t.Context())
	if err != nil || len(tools) != 2 || tools[0].Name != "mcp_1_echo" || tools[1].Name != "mcp_2_search" {
		t.Errorf("tools = %+v, %v", tools, err)
	}
	if remote.tools[0].Name != "search" {
		t.Error("the tool of the source was renamed")
	}
	for name, want := range map[string]string{"mcp_1_echo": "local", "mcp_2_search": "remote", "mcp_2_a_b": "nested", "mcp_1__odd": "odd"} {
		if r, err := aggregate.CallTool(t.Context(), name, nil); err != nil || !strings.Contains(string(r.Content[0]), want) {
			t.Errorf("%s: %s, %v", name, r.Content, err)
		}
	}
	for _, name := range []string{"mcp_3_x", "search", "mcp_2", "mcp_2_nope", "mcp_1_search"} {
		if _, err := aggregate.CallTool(t.Context(), name, nil); err == nil || !strings.Contains(err.Error(), "unknown tool: ") {
			t.Errorf("%s: %v", name, err)
		}
	}

	if tools, err := (&Aggregate{}).ListTools(t.Context()); err != nil || tools == nil || len(tools) != 0 {
		t.Errorf("no sources: %v, %v", tools, err)
	}
	dead := Source{"dead", &stubSource{err: errors.New("is down")}}
	tools, err = (&Aggregate{Sources: []Source{{"empty", &stubSource{}}, dead}}).ListTools(t.Context())
	if partial := new(PartialError); !errors.As(err, &partial) || tools == nil || len(tools) != 0 {
		t.Errorf("one source works, but has no tools: %v, %v", tools, err)
	}
	for _, sources := range [][]Source{{dead}, {dead, dead}} {
		tools, err := (&Aggregate{Sources: sources}).ListTools(t.Context())
		if partial := new(PartialError); err == nil || errors.As(err, &partial) || tools != nil {
			t.Errorf("none of %d sources works: %v, %v", len(sources), tools, err)
		}
	}
}

func TestAggregateAsksSourcesAtTheSameTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sources []Source
		for i := range 10 {
			sources = append(sources, Source{fmt.Sprint(i), &stubSource{tools: []Tool{{Name: "x"}}, wait: time.Second}})
		}
		start := time.Now()
		tools, err := (&Aggregate{Sources: sources}).ListTools(t.Context())
		if waited := time.Since(start); err != nil || len(tools) != 10 || waited != time.Second {
			t.Errorf("%d tools, %v after %s", len(tools), err, waited)
		}
	})
}

// waitingTransport is a server that never answers.
type waitingTransport struct{}

func (waitingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestClientDoesNotWaitLongForTools(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := NewClient("https://tools.example/mcp", nil, &http.Client{Transport: waitingTransport{}}, "").ListTools(t.Context())
		if waited := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || waited != listTimeout {
			t.Errorf("%v after %s", err, waited)
		}
	})
}

// One request may start only a few network calls, but have access to many servers.
func TestListsHaveTheirOwnAttempts(t *testing.T) {
	var sources []Source
	for i := range 5 {
		sources = append(sources, Source{fmt.Sprint(i), newUpstream(t, always(result(oneTool)))})
	}
	ctx, cancel := execution.WithScope(t.Context(), 1, time.Minute, time.Minute)
	defer cancel()
	tools, err := (&Aggregate{Sources: slices.Clone(sources)}).ListTools(ctx)
	if err != nil || len(tools) != 5 || execution.Attempts(ctx) != 0 {
		t.Fatalf("%d tools, %v, %d attempts of the request", len(tools), err, execution.Attempts(ctx))
	}
}

// answering is a server in the process.
type answering func() string

func (a answering) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(a()))}, nil
}

func TestListsAreRememberedForAWhile(t *testing.T) {
	for ttl, want := range map[string]time.Duration{
		"": 30 * time.Second, `,"ttlMs":3600000`: 30 * time.Second, `,"ttlMs":9223372036854775807`: 30 * time.Second,
		`,"ttlMs":5000`: 5 * time.Second, `,"ttlMs":0`: 0, `,"ttlMs":-1`: 0, `,"ttlMs":-9223372036854775808`: 0,
	} {
		synctest.Test(t, func(t *testing.T) {
			requests := 0
			client := NewClient("https://tools.example/mcp", nil, &http.Client{Transport: answering(func() string {
				requests++
				return strings.ReplaceAll(result(`{"tools":[],"content":[]`+ttl+`}`), "ID", fmt.Sprint(requests))
			})}, "")
			ask := func(want int) {
				t.Helper()
				if _, err := client.ListTools(t.Context()); err != nil || requests != want {
					t.Errorf("%q: %d requests, %v; want %d", ttl, requests, err, want)
				}
			}
			call := func(want int) {
				t.Helper()
				if _, err := client.CallTool(t.Context(), "x", nil); err != nil || requests != want {
					t.Errorf("%q: %d requests after a call, %v; want %d", ttl, requests, err, want)
				}
			}
			ask(1)
			if want > 0 {
				time.Sleep(want - time.Nanosecond)
				ask(1)
				time.Sleep(time.Nanosecond)
			}
			ask(2)
			// An older list is good enough to know what a call needs.
			time.Sleep(listTTL - time.Nanosecond)
			call(3)
			time.Sleep(time.Nanosecond)
			call(5)
		})
	}
}

// A server can be replaced by one with other tools or of another revision.
func TestClientForgetsAServerThatRefusesACall(t *testing.T) {
	var replaced atomic.Bool
	u := newUpstream(t, func(m received) (int, string) {
		switch latest := m.Header.Get("Mcp-Protocol-Version") == ProtocolVersionLatest; {
		case latest && replaced.Load():
			return http.StatusBadRequest, failure(ErrCodeUnsupportedVersion, `{"supported":["2025-11-25"]}`)
		case m.Method == MethodToolsList:
			return http.StatusOK, result(oneTool)
		case m.Params.Name == "y":
			return http.StatusOK, failure(ErrCodeInvalidParams, "null")
		}
		return http.StatusOK, result(`{"content":[]}`)
	})
	var got []string
	for _, tool := range []string{"x", "y", "x"} {
		_, err := u.CallTool(t.Context(), tool, nil)
		got = append(got, fmt.Sprint(err == nil))
	}
	replaced.Store(true)
	for range 2 {
		_, err := u.CallTool(t.Context(), "x", nil)
		got = append(got, fmt.Sprint(err == nil))
	}
	if got := strings.Join(got, " "); got != "true false true false true" {
		t.Errorf("calls succeeded: %s", got)
	}
	want := "2026-07-28 tools/list, 2026-07-28 tools/call, 2026-07-28 tools/call, 2026-07-28 tools/call, 2026-07-28 tools/call, " +
		"2026-07-28 tools/list, 2025-11-25 tools/list, 2025-11-25 tools/call"
	if got := u.methods(); got != want {
		t.Errorf("requests = %s\nwant %s", got, want)
	}
}
