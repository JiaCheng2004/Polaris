package transport

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/gorilla/websocket"
)

// acme returns a client of the provider that handler implements.
func acme(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return New(Options{BaseURL: server.URL, ProviderName: "Acme", ProviderSlug: "acme"})
}

func reply(status int, contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

// Whatever goes wrong with a response, the attempt reports the error that the
// caller sees, once.
func TestAttemptReportsTheOutcomeOfItsResponse(t *testing.T) {
	redirect := func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) }
	cutOff := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"id":`)
	}
	missingID := apierror.InvalidResponse("Acme returned no ID.")
	tests := []struct {
		name       string
		handler    http.HandlerFunc
		mods       []ReqOption
		wantStatus int
		wantCode   string
	}{
		{name: "valid", handler: reply(200, "application/json", `{"id":"1"}`), wantStatus: 200},
		{name: "valid, long body", handler: reply(200, "application/json", `{"id":"1"}`), mods: []ReqOption{WithLongBody()}, wantStatus: 200},
		{name: "malformed", handler: reply(200, "application/json", `{"id":`), wantStatus: 200, wantCode: "provider_invalid_response"},
		{name: "malformed, long body", handler: reply(200, "application/json", `{"id":`), mods: []ReqOption{WithLongBody()}, wantStatus: 200, wantCode: "provider_invalid_response"},
		{name: "refused by the adapter", handler: reply(200, "application/json", `{"id":""}`), wantStatus: 200, wantCode: missingID.Code},
		{name: "cut off", handler: cutOff, wantStatus: 200, wantCode: "provider_invalid_response"},
		{name: "redirect", handler: redirect, wantStatus: 302, wantCode: "provider_redirect_rejected"},
		{name: "invalid request", handler: reply(400, "application/json", `{}`), wantStatus: 400, wantCode: "provider_bad_request"},
		{name: "overload", handler: reply(503, "text/plain", "busy"), wantStatus: 503, wantCode: "provider_server_error"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx, gate := executiontest.Record(context.Background())
			var response struct{ ID string }
			err := acme(t, test.handler).JSONValidate(ctx, http.MethodPost, "/v1", struct{}{}, &response, func() error {
				if response.ID == "" {
					return missingID
				}
				return nil
			}, test.mods...)
			outcome := gate.Only(t)
			if outcome.Status != test.wantStatus || outcome.Local || outcome.Unreachable || outcome.Latency <= 0 {
				t.Errorf("outcome = %+v, want status %d", outcome, test.wantStatus)
			}
			if test.wantCode == "" {
				if err != nil || outcome.Err != nil {
					t.Errorf("error = %v, outcome = %v, want none", err, outcome.Err)
				}
				return
			}
			wantCode(t, err, test.wantCode)
			if test.name != "cut off" { // the attempt keeps the more precise network error
				wantCode(t, outcome.Err, test.wantCode)
			} else if !errors.Is(outcome.Err, io.ErrUnexpectedEOF) {
				t.Errorf("outcome = %+v, want a response that was cut off", outcome)
			}
		})
	}
}

func TestAttemptNamesProviderAndModel(t *testing.T) {
	ctx, gate := executiontest.Record(execution.WithModel(context.Background(), "acme/large"))
	client := acme(t, reply(http.StatusNoContent, "", ""))
	if err := client.JSON(ctx, http.MethodPost, "/", nil, nil); err != nil {
		t.Fatal(err)
	}
	// Requests that an adapter makes on its own count in the same way.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, client.BaseURL(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.HTTPClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if want := []string{"admit acme acme/large", "finish", "admit acme acme/large", "finish"}; !slices.Equal(gate.Events(), want) {
		t.Fatalf("events = %q, want %q", gate.Events(), want)
	}

	unnamed := New(Options{BaseURL: client.BaseURL(), ProviderName: " Example AI "})
	ctx, gate = executiontest.Record(context.Background())
	_ = unnamed.JSON(ctx, http.MethodGet, "/", nil, nil)
	if events := gate.Events(); events[0] != "admit example ai " {
		t.Fatalf("events = %q", events)
	}
}

func TestUnreachableProviderIsReportedAsSuch(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	untrusted := httptest.NewUnstartedServer(http.NotFoundHandler())
	untrusted.Config.ErrorLog = log.New(io.Discard, "", 0)
	untrusted.StartTLS()
	defer untrusted.Close()
	for name, url := range map[string]string{"refused connection": server.URL, "untrusted certificate": untrusted.URL} {
		t.Run(name, func(t *testing.T) {
			ctx, gate := executiontest.Record(context.Background())
			client := New(Options{BaseURL: url, ProviderName: "Acme", ProviderSlug: "acme"})
			wantCode(t, client.JSON(ctx, http.MethodGet, "/", nil, nil), "provider_transport_error")
			if outcome := gate.Only(t); !outcome.Unreachable || outcome.Local || outcome.Err == nil || outcome.Status != 0 {
				t.Fatalf("outcome = %+v, want an unreachable provider", outcome)
			}
		})
	}
}

// A provider that accepts a request and never answers is reachable.
func TestProviderThatDoesNotAnswerIsReachable(t *testing.T) {
	release := make(chan struct{})
	client := acme(t, func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)
	client.httpClient = wrapHTTPClient(&http.Client{Timeout: 50 * time.Millisecond}, "acme")
	ctx, gate := executiontest.Record(context.Background())
	wantCode(t, client.JSON(ctx, http.MethodGet, "/", nil, nil), "provider_timeout")
	if outcome := gate.Only(t); outcome.Unreachable || outcome.Local || !errors.Is(outcome.Err, context.DeadlineExceeded) {
		t.Fatalf("outcome = %+v, want a timeout of the provider", outcome)
	}
}

func TestClientTimeoutCoversTheResponseBody(t *testing.T) {
	client := acme(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	client.httpClient = wrapHTTPClient(&http.Client{Timeout: 50 * time.Millisecond}, "acme")
	ctx, gate := executiontest.Record(context.Background())
	var out struct{}
	wantCode(t, client.JSON(ctx, http.MethodGet, "/", nil, &out), "provider_timeout")
	if outcome := gate.Only(t); outcome.Status != http.StatusOK || outcome.Err == nil || outcome.Local {
		t.Fatalf("outcome = %+v, want a timeout of the provider", outcome)
	}
}

func TestSilentStreamIsTheProvidersFailure(t *testing.T) {
	client := acme(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, gate := executiontest.Record(context.Background())
	ctx, cancel := execution.WithScope(ctx, 1, time.Minute, 20*time.Millisecond)
	defer cancel()
	resp, err := client.Stream(ctx, http.MethodGet, "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resp.Body.Read(make([]byte, 1)); !errors.Is(err, execution.ErrStreamIdleTimeout) {
		t.Fatalf("Read() = %v, want an idle timeout", err)
	}
	_ = resp.Body.Close()
	if outcome := gate.Only(t); !errors.Is(outcome.Err, execution.ErrStreamIdleTimeout) || outcome.Local {
		t.Fatalf("outcome = %+v, want the provider's idle timeout", outcome)
	}
}

func TestStreamProvesHealthWithItsFirstData(t *testing.T) {
	proceed := make(chan struct{})
	events := func(status int, contentType string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "data: 1\n\n")
			w.(http.Flusher).Flush()
			<-proceed
		}
	}
	defer close(proceed)
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		want    []string
	}{
		"event stream":  {events(200, "text/event-stream; charset=utf-8"), []string{"admit acme ", "streaming"}},
		"AWS events":    {events(200, "application/vnd.amazon.eventstream"), []string{"admit acme ", "streaming"}},
		"JSON lines":    {events(200, "application/x-ndjson"), []string{"admit acme ", "streaming"}},
		"JSON document": {events(200, "application/json"), []string{"admit acme "}},
		"error stream":  {events(500, "text/event-stream"), []string{"admit acme "}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, gate := executiontest.Record(context.Background())
			resp, err := acme(t, test.handler).Send(ctx, http.MethodGet, "/", nil)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err := resp.Body.Read(make([]byte, 1)); err != nil {
					t.Fatal(err)
				}
			}
			if got := gate.Events(); !slices.Equal(got, test.want) {
				t.Errorf("events = %q, want %q", got, test.want)
			}
			proceed <- struct{}{}
			_ = resp.Body.Close()
		})
	}
}

func TestCallerThatLeavesDoesNotBlameTheProvider(t *testing.T) {
	ctx, gate := executiontest.Record(context.Background())
	ctx, cancel := context.WithCancel(ctx)
	client := acme(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	resp, err := client.Stream(ctx, http.MethodGet, "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("the body of a cancelled request ended normally")
	}
	_ = resp.Body.Close()
	if outcome := gate.Only(t); !outcome.Local {
		t.Fatalf("outcome = %+v, want a local one", outcome)
	}
}

func TestRefusedRequestsAreNotSent(t *testing.T) {
	sent := 0
	client := acme(t, func(http.ResponseWriter, *http.Request) { sent++ })
	ctx, gate := executiontest.Record(context.Background())
	gate.Refusal = errors.New("circuit open")
	client.retry = RetryPolicy{MaxAttempts: 3}
	wantCode(t, client.JSON(ctx, http.MethodGet, "/", nil, nil), "provider_unavailable")
	if want := []string{"admit acme "}; sent != 0 || !slices.Equal(gate.Events(), want) {
		t.Fatalf("%d requests and events %q, want none and %q", sent, gate.Events(), want)
	}
}

// What a request may have cost depends on what became of all its attempts.
func TestCallsTellWhatMayHaveBeenCharged(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for name, test := range map[string]struct {
		statuses []int
		refusal  error
		want     execution.Exposure
	}{
		"open circuit":           {refusal: errors.New("circuit open"), want: execution.Unsent},
		"unreachable":            {want: execution.Unsent},
		"refused":                {statuses: []int{429, 500}, want: execution.Refused},
		"answered at last":       {statuses: []int{500, 200}, want: execution.Exposed},
		"answer lost by a proxy": {statuses: []int{504, 429}, want: execution.Exposed},
	} {
		t.Run(name, func(t *testing.T) {
			url := closed.URL
			if test.statuses != nil {
				answered := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(test.statuses[answered])
					_, _ = io.WriteString(w, "{}")
					answered++
				}))
				defer server.Close()
				url = server.URL
			}
			client := New(Options{BaseURL: url, ProviderName: "Acme", ProviderSlug: "acme", Retry: RetryPolicy{MaxAttempts: 2, InitialDelay: 1}})
			ctx, gate := executiontest.Record(context.Background())
			gate.Refusal = test.refusal
			var calls execution.Calls
			ctx = calls.Follow(execution.WithModel(ctx, "acme/large"))
			_ = client.JSON(ctx, http.MethodGet, "/", nil, nil)
			if got := calls.Exposure(); got != test.want {
				t.Fatalf("exposure = %d, want %d after %+v", got, test.want, gate.Outcomes())
			}
		})
	}
}

func TestEveryRoundTripIsOneAttempt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/end", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client := wrapHTTPClient(WrapHTTPClient(&http.Client{Transport: WrapRoundTripper(nil)}), "acme")
	get := func(attempts int) (*executiontest.Gate, error) {
		ctx, gate := executiontest.Record(context.Background())
		ctx, cancel := execution.WithScope(ctx, attempts, time.Minute, time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/start", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return gate, err
	}
	if gate, err := get(2); err != nil || len(gate.Outcomes()) != 2 {
		t.Fatalf("two attempts: %v, %+v", err, gate.Outcomes())
	}
	if gate, err := get(1); !errors.Is(err, execution.ErrAttemptBudgetExhausted) || !gate.Outcomes()[1].Local {
		t.Fatalf("one attempt: %v, %+v", err, gate.Outcomes())
	}
}

func TestRewrappingKeepsTheNewTimeoutAndProvider(t *testing.T) {
	inner := wrapRoundTripper(nil, "acme", time.Second)
	outer, ok := wrapRoundTripper(inner, "", time.Minute).(*attemptRoundTripper)
	if !ok || outer.provider != "acme" || outer.timeout != time.Minute || outer.next != http.DefaultTransport {
		t.Fatalf("wrapped = %+v", outer)
	}
	if kept := wrapRoundTripper(inner, "", 0).(*attemptRoundTripper); kept.timeout != time.Second {
		t.Fatalf("timeout = %v, want the old one", kept.timeout)
	}
}

type idleRecorder struct {
	http.RoundTripper
	closed bool
}

func (r *idleRecorder) CloseIdleConnections() { r.closed = true }

func TestIdleConnectionsOfAWrappedClientCanBeClosed(t *testing.T) {
	t.Parallel()

	inner := &idleRecorder{}
	WrapHTTPClient(&http.Client{Transport: inner}).CloseIdleConnections()
	if !inner.closed {
		t.Error("the call did not reach the transport")
	}
}

func TestDialWebSocket(t *testing.T) {
	upgrade := func(w http.ResponseWriter, r *http.Request) {
		if conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil); err == nil {
			_, _, _ = conn.ReadMessage()
			_ = conn.Close()
		}
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    execution.Outcome
	}{
		{name: "connected", handler: upgrade, want: execution.Outcome{Status: 101}},
		{name: "refused credentials", handler: reply(401, "", "no"), want: execution.Outcome{Status: 401}},
		{name: "no WebSocket", handler: reply(200, "", "hello"), want: execution.Outcome{Status: 200, Err: websocket.ErrBadHandshake}},
		{name: "unreachable", want: execution.Outcome{Unreachable: true}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			address := closed.URL
			if test.handler != nil {
				server := httptest.NewServer(test.handler)
				defer server.Close()
				address = server.URL
			}
			ctx, gate := executiontest.Record(context.Background())
			conn, attempt, resp, err := DialWebSocket(ctx, "acme", &websocket.Dialer{}, strings.Replace(address, "http", "ws", 1), nil)
			if connected := conn != nil; connected != (test.want.Status == 101) || connected != (err == nil) || connected != (attempt != nil) {
				t.Fatalf("DialWebSocket() = %v, %v, %v", conn, attempt, err)
			}
			if resp != nil && resp.StatusCode != test.want.Status {
				t.Fatalf("status = %d", resp.StatusCode)
			}
			if conn != nil {
				if events := gate.Events(); !slices.Equal(events, []string{"admit acme ", "streaming"}) {
					t.Fatalf("events of an open connection: %q", events)
				}
				_ = conn.Close()
				attempt.Finish()
			}
			got := gate.Only(t)
			if got.Status != test.want.Status || got.Unreachable != test.want.Unreachable || test.want.Err != nil && !errors.Is(got.Err, test.want.Err) || got.Local {
				t.Fatalf("outcome = %+v, want %+v", got, test.want)
			}
		})
	}

	ctx, cancel := execution.WithScope(context.Background(), 1, time.Minute, time.Minute)
	defer cancel()
	if err := execution.AcquireOutboundAttempt(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := DialWebSocket(ctx, "acme", &websocket.Dialer{}, "ws://unused.invalid", nil); !errors.Is(err, execution.ErrAttemptBudgetExhausted) {
		t.Fatalf("DialWebSocket() = %v, want an exhausted budget", err)
	}
}
