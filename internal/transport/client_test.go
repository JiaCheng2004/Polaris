package transport

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
)

func testClient(t *testing.T, baseURL string, retry RetryPolicy) *Client {
	t.Helper()
	return New(Options{
		BaseURL:      baseURL,
		ProviderName: "TestProvider",
		Retry:        retry,
		HTTPClient:   &http.Client{Timeout: 5 * time.Second},
	})
}

func TestJSONSuccessDecodes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"q":"ping"}` {
			t.Errorf("body = %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answer":"pong"}`))
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 1})
	var out struct {
		Answer string `json:"answer"`
	}
	if err := client.JSON(context.Background(), http.MethodPost, "/v1/x", map[string]string{"q": "ping"}, &out); err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	if out.Answer != "pong" {
		t.Fatalf("answer = %q", out.Answer)
	}
}

func TestJSONRejectsOversizedSuccessResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"value":"this payload is intentionally too large"}`))
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, RetryPolicy{})
	for name, out := range map[string]any{"decoded": &map[string]any{}, "ignored": nil} {
		err := client.JSON(context.Background(), http.MethodGet, "/", nil, out, WithMaxResponseBytes(16))
		var apiErr *apierror.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "provider_response_too_large" {
			t.Fatalf("%s response: error = %#v, want provider_response_too_large", name, err)
		}
	}
}

func TestJSONErrorTranslatorInvoked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"oops":"bad"}`))
	}))
	defer srv.Close()

	client := New(Options{
		BaseURL:      srv.URL,
		ProviderName: "TestProvider",
		Retry:        RetryPolicy{MaxAttempts: 1},
		HTTPClient:   &http.Client{Timeout: 5 * time.Second},
		ErrorTranslator: func(_ string, status int, _ http.Header, body []byte) *apierror.APIError {
			return apierror.NewError(status, "invalid_request_error", "custom_code", "", string(body))
		},
	})
	err := client.JSON(context.Background(), http.MethodPost, "/v1/x", map[string]string{"q": "x"}, nil)
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %v, want APIError", err)
	}
	if apiErr.Code != "custom_code" || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("apiErr = %#v", apiErr)
	}
}

func TestRetriesRetryableStatusThenSucceeds(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 3, InitialDelay: time.Millisecond, MaxDelay: time.Millisecond})
	if err := client.JSON(context.Background(), http.MethodPost, "/", map[string]int{"a": 1}, nil, WithRetryable()); err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls = %d, want 2", got)
	}
}

func TestNonIdempotentRequestIsNotRetriedByDefault(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 3, InitialDelay: time.Millisecond})
	err := client.JSON(context.Background(), http.MethodPost, "/generation", map[string]int{"a": 1}, nil)
	if err == nil {
		t.Fatal("JSON() error = nil, want provider error")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1 for a non-idempotent POST", got)
	}
}

func TestNoRetryWhenMaxAttemptsOne(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	// MaxAttempts=1 models a non-idempotent provider operation: the 5xx must
	// surface after exactly one attempt, never a retry.
	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 1})
	resp, err := client.Do(context.Background(), Request{Method: http.MethodPost, Path: "/", Body: []byte(`{}`), Retryable: true})
	if err != nil {
		t.Fatalf("Do() unexpected transport error = %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
}

// TestInterruptedBackoffReturnsErrorNotDrainedResponse is the B2 regression: the
// old per-provider loops, when a backoff sleep was interrupted after a retryable
// status, returned the drained+closed response as if it were a success. Do must
// return an error and no response instead.
func TestInterruptedBackoffReturnsErrorNotDrainedResponse(t *testing.T) {
	restore := backoffSleep
	t.Cleanup(func() { backoffSleep = restore })
	// Simulate an interrupted sleep on the first (and only) backoff.
	backoffSleep = func(context.Context, time.Duration) error { return context.Canceled }

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 3, InitialDelay: time.Second})
	resp, err := client.Do(context.Background(), Request{Method: http.MethodPost, Path: "/", Body: []byte(`{}`), Retryable: true})
	if resp != nil {
		_ = resp.Body.Close()
		t.Fatalf("Do() returned a response after interrupted backoff; want nil")
	}
	if err == nil {
		t.Fatal("Do() error = nil after interrupted backoff; want error")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1 (no retry after interrupted sleep)", got)
	}
}

func TestRetryAfterDecidesWhetherToRetry(t *testing.T) {
	tests := []struct {
		name       string
		retryAfter string
		wantCalls  int32
		wantHint   time.Duration
	}{
		{name: "short hint is honored", retryAfter: "0", wantCalls: 2},
		{name: "long hint is passed on", retryAfter: "120", wantCalls: 1, wantHint: 2 * time.Minute},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", test.retryAfter)
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer srv.Close()

			client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 2, InitialDelay: time.Millisecond, MaxDelay: time.Millisecond})
			err := client.JSON(context.Background(), http.MethodPost, "/", struct{}{}, nil, WithRetryable())
			var apiErr *apierror.APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests {
				t.Fatalf("JSON() error = %v, want 429", err)
			}
			if apiErr.RetryAfter != test.wantHint {
				t.Fatalf("RetryAfter = %v, want %v", apiErr.RetryAfter, test.wantHint)
			}
			if got := calls.Load(); got != test.wantCalls {
				t.Fatalf("calls = %d, want %d", got, test.wantCalls)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestTransportErrorsAreRepeatedOnlyWhenSafeAndUseful(t *testing.T) {
	broken := &net.OpError{Op: "read", Err: errors.New("connection reset by peer")}
	untrusted := &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}
	tests := []struct {
		name      string
		method    string
		connected bool
		err       error
		wantCalls int
	}{
		// A generation whose connection broke may have run and been billed.
		{name: "generation that was sent", method: http.MethodPost, connected: true, err: broken, wantCalls: 1},
		{name: "generation that was never sent", method: http.MethodPost, err: broken, wantCalls: 3},
		{name: "query that was sent", method: http.MethodGet, connected: true, err: broken, wantCalls: 3},
		{name: "untrusted certificate", method: http.MethodGet, err: untrusted, wantCalls: 1},
		{name: "server without TLS", method: http.MethodGet, err: tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}, wantCalls: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			client := New(Options{
				BaseURL:      "http://provider.test",
				ProviderName: "TestProvider",
				Retry:        RetryPolicy{MaxAttempts: 3, InitialDelay: time.Nanosecond, MaxDelay: time.Nanosecond},
				HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					if test.connected {
						httptrace.ContextClientTrace(req.Context()).GotConn(httptrace.GotConnInfo{})
					}
					return nil, test.err
				})},
			})
			if err := client.JSON(context.Background(), test.method, "/", nil, nil, WithRetryable()); err == nil {
				t.Fatal("JSON() error = nil")
			}
			if calls != test.wantCalls {
				t.Fatalf("calls = %d, want %d", calls, test.wantCalls)
			}
		})
	}
}

func TestRetriesNeedPermission(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 3, InitialDelay: time.Nanosecond, MaxDelay: time.Nanosecond})

	ctx, gate := executiontest.Record(context.Background())
	gate.NoRetries = true
	if err := client.JSON(ctx, http.MethodGet, "/", nil, nil); err == nil || calls.Load() != 1 {
		t.Fatalf("%d calls and %v, want one failed call", calls.Load(), err)
	}
	if want := []string{"admit testprovider ", "retry testprovider", "finish"}; !slices.Equal(gate.Events(), want) {
		t.Fatalf("events = %q, want %q", gate.Events(), want)
	}
}

// Nobody waits for the answer any more, so asking for a retry would only take
// one from another request.
func TestNoRetryAfterTheRequestEnded(t *testing.T) {
	ctx, gate := executiontest.Record(context.Background())
	ctx, cancel := context.WithCancel(ctx)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	client := New(Options{
		BaseURL:      srv.URL,
		ProviderName: "TestProvider",
		Retry:        RetryPolicy{MaxAttempts: 3, InitialDelay: time.Nanosecond, MaxDelay: time.Nanosecond},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := http.DefaultTransport.RoundTrip(req)
			cancel()
			return resp, err
		})},
	})
	if err := client.JSON(ctx, http.MethodGet, "/", nil, nil); err == nil {
		t.Fatal("JSON() error = nil")
	}
	if events := gate.Events(); slices.Contains(events, "retry testprovider") {
		t.Fatalf("events = %q", events)
	}
}

func TestRequestBodyReplayedIdenticallyAcrossRetries(t *testing.T) {
	var (
		mu     sync.Mutex
		bodies []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(data))
		n := len(bodies)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 2, InitialDelay: time.Millisecond, MaxDelay: time.Millisecond})
	if err := client.JSON(context.Background(), http.MethodPost, "/", map[string]string{"payload": "value"}, nil, WithRetryable()); err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("attempts = %d, want 2", len(bodies))
	}
	if bodies[0] != bodies[1] || bodies[0] != `{"payload":"value"}` {
		t.Fatalf("replayed bodies differ: %q vs %q", bodies[0], bodies[1])
	}
}

func TestBodyReaderForcesSingleAttempt(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 3, InitialDelay: time.Millisecond})
	resp, err := client.Do(context.Background(), Request{Method: http.MethodPut, Path: "/", BodyReader: strings.NewReader("stream-body")})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1 (BodyReader must not be replayed)", got)
	}
}

func TestAuthFuncSeesBodyAndDecoratesRequest(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("X-Signature")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	client := New(Options{
		BaseURL:      srv.URL,
		ProviderName: "TestProvider",
		Retry:        RetryPolicy{MaxAttempts: 1},
		HTTPClient:   &http.Client{Timeout: 5 * time.Second},
		Auth: func(req *http.Request, body []byte) error {
			req.Header.Set("X-Signature", "sig:"+string(body))
			return nil
		},
	})
	if err := client.JSON(context.Background(), http.MethodPost, "/", map[string]string{"k": "v"}, nil); err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	if gotAuth != `sig:{"k":"v"}` {
		t.Fatalf("auth header = %q", gotAuth)
	}
}

func TestStreamReturnsBodyForReading(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: hello\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 1})
	resp, err := client.Stream(context.Background(), http.MethodPost, "/", map[string]bool{"stream": true})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(data), "hello") {
		t.Fatalf("stream body = %q", data)
	}
}

func TestStreamIsNotCutOffByUnaryHTTPClientTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(": connected\n\n"))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		time.Sleep(75 * time.Millisecond)
		_, _ = w.Write([]byte("data: late\n\n"))
	}))
	defer srv.Close()

	client := New(Options{
		BaseURL:      srv.URL,
		ProviderName: "TestProvider",
		Retry:        RetryPolicy{MaxAttempts: 1},
		HTTPClient:   &http.Client{Timeout: 20 * time.Millisecond},
	})
	resp, err := client.Stream(context.Background(), http.MethodPost, "/", map[string]bool{"stream": true})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read delayed stream: %v", err)
	}
	if !strings.Contains(string(data), "late") {
		t.Fatalf("stream body = %q", data)
	}
}

func TestMissingObjectIsAnErrorUnlessTheCallerExpectsIt(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusGone, http.StatusForbidden} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		defer srv.Close()

		client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 1})
		if err := client.JSON(t.Context(), http.MethodDelete, "/v1/x", nil, nil); err == nil {
			t.Errorf("%d was taken for success", status)
		}
		err := client.JSON(t.Context(), http.MethodDelete, "/v1/x", nil, nil, WithMissingOK())
		if missing := status != http.StatusForbidden; (err == nil) != missing {
			t.Errorf("%d with WithMissingOK: error = %v", status, err)
		}
	}
}

func TestRequestsNameTheirFormat(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 1})

	stream := func(mods ...ReqOption) error {
		resp, err := client.Stream(t.Context(), http.MethodPost, "/v1/x", struct{}{}, mods...)
		if err == nil {
			err = resp.Body.Close()
		}
		return err
	}
	for name, test := range map[string]struct {
		send                func() error
		contentType, accept string
	}{
		"JSON":            {func() error { return client.JSON(t.Context(), http.MethodPost, "/v1/x", struct{}{}, nil) }, "application/json", "application/json"},
		"without content": {func() error { return client.JSON(t.Context(), http.MethodGet, "/v1/x", nil, nil) }, "", "application/json"},
		"stream":          {func() error { return stream() }, "application/json", "application/json"},
		"events":          {func() error { return stream(WithAccept("text/event-stream")) }, "application/json", "text/event-stream"},
	} {
		if err := test.send(); err != nil {
			t.Fatal(err)
		}
		if got.Get("Content-Type") != test.contentType || got.Get("Accept") != test.accept {
			t.Errorf("%s: Content-Type %q, Accept %q", name, got.Get("Content-Type"), got.Get("Accept"))
		}
	}
}

// What only the headers of an error say is kept, but does not replace what its
// content says.
func TestErrorsKeepTheHeadersOfTheProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.Header().Set("X-Request-Id", "upstream-1")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	for content, want := range map[time.Duration]time.Duration{0: 7 * time.Second, 3 * time.Second: 3 * time.Second} {
		client := New(Options{
			BaseURL: srv.URL, ProviderName: "TestProvider", Retry: RetryPolicy{MaxAttempts: 1},
			ErrorTranslator: func(name string, status int, _ http.Header, _ []byte) *apierror.APIError {
				translated := apierror.ProviderAPIError(name, status, apierror.ProviderErrorDetails{})
				translated.RetryAfter = content
				return translated
			},
		})
		err := client.JSON(t.Context(), http.MethodPost, "/v1/x", struct{}{}, nil)
		var refusal *apierror.APIError
		if !errors.As(err, &refusal) || refusal.RetryAfter != want || !strings.HasSuffix(refusal.Upstream, ` request_id="upstream-1"`) {
			t.Errorf("error = %#v, want to wait for %s", refusal, want)
		}
	}
}

// A stream is exempt from the timeout of the client, but not its beginning.
func TestStreamGivesUpOnAProviderThatDoesNotAnswer(t *testing.T) {
	left := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
		close(left)
	}))
	defer srv.Close()

	client := New(Options{BaseURL: srv.URL, ProviderName: "TestProvider", Timeout: 50 * time.Millisecond, Retry: RetryPolicy{MaxAttempts: 1}})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := client.Stream(ctx, http.MethodPost, "/v1/x", struct{}{}); err == nil || ctx.Err() != nil {
		t.Errorf("error = %v, context: %v", err, ctx.Err())
	}
	<-left
}

func TestQueryAndPerRequestHeaders(t *testing.T) {
	var (
		gotQuery  string
		gotHeader string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		gotHeader = r.Header.Get("anthropic-beta")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 1})
	q := map[string][]string{"model": {"gpt-6.2-sol"}}
	if err := client.JSON(context.Background(), http.MethodGet, "/models", nil, nil, WithQuery(q), WithHeader("anthropic-beta", "files-api-2025-04-14")); err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	if gotQuery != "model=gpt-6.2-sol" {
		t.Fatalf("query = %q", gotQuery)
	}
	if gotHeader != "files-api-2025-04-14" {
		t.Fatalf("beta header = %q", gotHeader)
	}
}

func TestTransportErrorTranslated(t *testing.T) {
	// No server listening -> connection refused -> transport error, no retry.
	client := testClient(t, "http://127.0.0.1:1", RetryPolicy{MaxAttempts: 1})
	err := client.JSON(context.Background(), http.MethodPost, "/", map[string]int{}, nil)
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) || apiErr.Type != "provider_error" {
		t.Fatalf("error = %v, want provider_error APIError", err)
	}
}

func TestRetriesShareInboundAttemptBudget(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, RetryPolicy{MaxAttempts: 5, InitialDelay: time.Nanosecond, MaxDelay: time.Nanosecond})
	ctx, cancel := execution.WithScope(context.Background(), 2, time.Second, time.Second)
	defer cancel()
	_, err := client.Do(ctx, Request{Method: http.MethodGet, Path: "/"})
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "provider_attempt_budget_exhausted" {
		t.Fatalf("Do() error = %v, want attempt-budget API error", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("network calls = %d, want 2", got)
	}
}
