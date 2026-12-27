package broker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/trace"
)

func text(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

const (
	ping  = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	event = `data: {"jsonrpc":"2.0","method":"notifications/message"}` + "\n\n"
)

// sendEvent begins a stream of events.
func sendEvent(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, event)
	w.(http.Flusher).Flush()
}

func TestProxyPassesOn(t *testing.T) {
	provider, propagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	defer func() {
		otel.SetTracerProvider(provider)
		otel.SetTextMapPropagator(propagator)
	}()
	otel.SetTracerProvider(trace.NewTracerProvider())
	otel.SetTextMapPropagator(propagation.TraceContext{})

	var got *http.Request
	var body []byte
	g := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "session")
		w.Header().Set("X-Accel-Buffering", "no")
		w.Header().Set("Set-Cookie", "a=b")
		w.Header().Set("Www-Authenticate", "Bearer")
		w.Header().Set("X-Internal", "secret")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no such session"}`))
	})
	response := g.send(http.MethodPost, "/mcp/remote/rpc?cursor=a%20b", `{"jsonrpc":"2.0"}`,
		"Authorization", "Bearer of-the-caller", "Cookie", "c=d", "X-Forwarded-For", "10.0.0.1", "X-Api-Key", "key",
		"Content-Type", "application/json", "Accept", "application/json, text/event-stream", "Mcp-Session-Id", "session", "Last-Event-Id", "7",
		"MCP-Protocol-Version", "2026-07-28", "Mcp-Method", "tools/call", "Mcp-Name", "x", "Mcp-Param-Region", "us-west1")
	if answer := g.read(response); response.StatusCode != http.StatusNotFound || answer != `{"error":"no such session"}` {
		t.Errorf("answer = %d %s", response.StatusCode, answer)
	}
	if got.Method != http.MethodPost || got.RequestURI != "/mcp/rpc?cursor=a%20b" || string(body) != `{"jsonrpc":"2.0"}` {
		t.Errorf("request = %s %s %s", got.Method, got.RequestURI, body)
	}
	for name, want := range map[string]string{
		"Authorization": "Bearer of-the-operator", "Cookie": "", "X-Forwarded-For": "", "X-Api-Key": "",
		"Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Mcp-Session-Id": "session", "Last-Event-Id": "7",
		"Mcp-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "x", "Mcp-Param-Region": "us-west1",
	} {
		if value := got.Header.Get(name); value != want {
			t.Errorf("header %s of the request = %q, want %q", name, value, want)
		}
	}
	if got.Header.Get("Traceparent") == "" {
		t.Error("the trace ends at the gateway")
	}
	for name, want := range map[string]string{
		"Content-Type": "application/json", "Mcp-Session-Id": "session", "X-Content-Type-Options": "nosniff", "X-Accel-Buffering": "no",
		"Set-Cookie": "", "Www-Authenticate": "", "X-Internal": "",
	} {
		if value := response.Header.Get(name); value != want {
			t.Errorf("header %s of the answer = %q, want %q", name, value, want)
		}
	}

	response = g.send(http.MethodDelete, "/mcp/remote", "", "Mcp-Session-Id", "session")
	if response.StatusCode != http.StatusNotFound || got.Method != http.MethodDelete || got.RequestURI != "/mcp" || got.ContentLength != 0 {
		t.Errorf("DELETE = %d after %s %s with %d bytes", response.StatusCode, got.Method, got.RequestURI, got.ContentLength)
	}
}

func TestProxyRefusals(t *testing.T) {
	status := 0
	g := newGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://elsewhere.example/")
		w.WriteHeader(status)
	})
	for refused, code := range map[int]string{
		http.StatusUnauthorized: "provider_auth_failed", http.StatusForbidden: "provider_auth_failed",
		http.StatusFound: "provider_redirect_rejected", http.StatusPermanentRedirect: "provider_redirect_rejected",
	} {
		status = refused
		response := g.send(http.MethodPost, "/mcp/remote", "{}")
		g.refuses(response, http.StatusBadGateway, code)
		if response.Header.Get("Location") != "" {
			t.Error("the address of a redirect is passed on")
		}
	}
	for _, path := range []string{"/..%2Fadmin", "/a%2F..%2F..%2Fadmin", "/%2E%2E/admin", "/a;b"} {
		g.refuses(g.send(http.MethodPost, "/mcp/remote"+path, "{}"), http.StatusBadRequest, "invalid_binding_path")
	}

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	g.db.bindings[1].UpstreamURL = gone.URL
	for len(g.ended) > 0 {
		<-g.ended //nolint:errcheck // of the calls before
	}
	g.refuses(g.send(http.MethodPost, "/mcp/remote", "{}"), http.StatusBadGateway, "provider_transport_error")
	var refusal *apierror.APIError
	if err := <-g.ended; !errors.As(err, &refusal) || refusal.Upstream == "" || strings.Contains(refusal.Upstream+refusal.Message, gone.URL+"/") {
		t.Errorf("error = %+v", refusal)
	}
}

// An event must not wait in the gateway until more of them come.
func TestProxyStreamsAtOnce(t *testing.T) {
	received := make(chan struct{})
	g := newGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		sendEvent(w)
		<-received
		_, _ = io.WriteString(w, event)
	})
	response := g.send(http.MethodPost, "/mcp/remote", ping)
	reader := bufio.NewReader(response.Body)
	first, err := reader.ReadString('\n')
	close(received)
	rest, _ := io.ReadAll(reader)
	if err != nil || first+string(rest) != event+event {
		t.Errorf("events = %q, %q, %v", first, rest, err)
	}
}

func TestProxyHeadersComeBeforeTheFirstEvent(t *testing.T) {
	received := make(chan struct{})
	g := newGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-received
	})
	if response := g.send(http.MethodGet, "/mcp/remote", ""); response.StatusCode != http.StatusOK {
		t.Errorf("answer = %d", response.StatusCode)
	}
	close(received)
}

func TestProxyBrokenStream(t *testing.T) {
	breakOff := func(w http.ResponseWriter, _ *http.Request) {
		sendEvent(w)
		panic(http.ErrAbortHandler)
	}
	stop := func(w http.ResponseWriter, r *http.Request) {
		sendEvent(w)
		<-r.Context().Done()
	}
	for name, test := range map[string]struct {
		upstream  http.HandlerFunc
		method    string
		mcpMethod string
		code      string // empty if the answer is complete
	}{
		"an answer breaks off":      {breakOff, http.MethodPost, "tools/call", "provider_transport_error"},
		"a stream breaks off":       {breakOff, http.MethodGet, "", "provider_transport_error"},
		"a subscription breaks off": {breakOff, http.MethodPost, "subscriptions/listen", "provider_transport_error"},
		"an answer stops":           {stop, http.MethodPost, "tools/call", "provider_stream_idle_timeout"},
		"a stream without messages": {stop, http.MethodGet, "", ""},
		"a quiet subscription":      {stop, http.MethodPost, "subscriptions/listen", ""},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, test.upstream)
			g.config.Reliability.AttemptBudget.StreamIdleTimeout = 50 * time.Millisecond
			message := ""
			if test.method == http.MethodPost {
				message = strings.Replace(ping, "ping", test.mcpMethod, 1)
			}
			body, err := io.ReadAll(g.send(test.method, "/mcp/remote", message, "Mcp-Method", test.mcpMethod).Body)
			if string(body) != event || (err == nil) != (test.code == "") {
				t.Errorf("answer = %q, %v", body, err)
			}
			ended := <-g.ended
			var refusal *apierror.APIError
			if errors.As(ended, &refusal); (ended == nil) != (test.code == "") || refusal != nil && refusal.Code != test.code {
				t.Errorf("the request ended with %v", ended)
			}
		})
	}
}

// A server has to begin its answer soon, but then it can work for as long as it shows that
// it does.
func TestSlowServers(t *testing.T) {
	const timeout = 100 * time.Millisecond
	const answer = `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"done"}]}}`
	var silent atomic.Bool
	serve := func(w http.ResponseWriter, r *http.Request) {
		var message struct {
			ID     json.RawMessage
			Method string
		}
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
		}
		if message.Method == "tools/list" {
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"work"}]}}`, message.ID)
			return
		}
		if silent.Load() {
			_, _ = io.Copy(io.Discard, r.Body) // The server notices only then that the client leaves.
			<-r.Context().Done()
			return
		}
		sendEvent(w)
		time.Sleep(3 * timeout)
		_, _ = fmt.Fprintf(w, "data: "+answer+"\n\n", message.ID)
	}
	g := newGatewayWithin(t, timeout, serve)
	for path, tool := range map[string]string{"/mcp/remote": "work", "/mcp": "remote_work"} {
		call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `"}}`
		silent.Store(false)
		if body := g.read(g.send(http.MethodPost, path, call)); !strings.Contains(body, `"text":"done"`) {
			t.Errorf("%s: answer = %s", path, body)
		}
		if err := <-g.ended; err != nil {
			t.Errorf("%s: %v", path, err)
		}
		silent.Store(true)
		start := time.Now()
		response := g.send(http.MethodPost, path, call)
		if path == "/mcp" {
			if body := g.read(response); !strings.Contains(body, `"code":-32603`) {
				t.Errorf("%s: answer = %s", path, body)
			}
		} else {
			g.refuses(response, http.StatusGatewayTimeout, "provider_timeout")
		}
		if waited := time.Since(start); waited < timeout || waited > 5*time.Second {
			t.Errorf("%s: refused after %s", path, waited)
		}
		// For the aggregate, the request succeeds: its answer says that one tool has failed.
		if err := <-g.ended; (err == nil) != (path == "/mcp") {
			t.Errorf("%s: the log says %v", path, err)
		}
	}
}

func TestCallerLeaves(t *testing.T) {
	forwarded, stopped := make(chan struct{}), make(chan struct{})
	g := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // The server notices only then that the client leaves.
		close(forwarded)
		<-r.Context().Done()
		close(stopped)
	})
	g.db.toolsets["set"] = []string{"slow"}
	for path, began := range map[string]chan struct{}{"/mcp/remote": forwarded, "/mcp/local": g.running} {
		ctx, cancel := context.WithCancel(t.Context())
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, g.server.URL+path,
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slow"}}`))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			<-began
			cancel()
		}()
		if response, err := g.server.Client().Do(request); err == nil {
			_ = response.Body.Close()
			t.Errorf("%s: answer = %d", path, response.StatusCode)
		}
		var refusal *apierror.APIError
		if err := <-g.ended; !errors.As(err, &refusal) || refusal.Code != apierror.ClientDisconnected {
			t.Errorf("%s: the request ended with %v", path, err)
		}
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Error("the request to the server goes on")
	}
}

func TestOversizedBody(t *testing.T) {
	g := newGateway(t, unused)
	for _, path := range []string{"/mcp/remote", "/mcp/local", "/mcp"} {
		g.refuses(g.send(http.MethodPost, path, strings.Repeat(" ", 9<<20)), http.StatusRequestEntityTooLarge, "request_body_too_large")
	}
}
