package gateway

import (
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
)

func chaosEngine(t *testing.T, upstreamURL string, mgr *reliability.Manager) http.Handler {
	t.Helper()
	cfg := testConfigWithProviderBaseURLs(t, map[string]string{"openai": upstreamURL + "/v1"})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{Name: "k", KeyHash: middleware.HashAPIKey("secret"), RateLimit: "1000000/min", AllowedModels: []string{"openai/*"}},
	}
	return newGateway(t, Dependencies{Config: cfg, Reliability: mgr})
}

func chatRequest(engine http.Handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

// TestChaosFaultMatrix drives a fault-injecting upstream across the unary chat
// surface and asserts every client-visible failure is a well-formed error
// envelope (never a panic or a raw upstream leak), and that no goroutine leaks.
func TestChaosFaultMatrix(t *testing.T) {
	before := runtime.NumGoroutine()

	cases := []struct {
		name       string
		handler    http.HandlerFunc
		wantStatus int // 0 = any client/server error ≥ 400
	}{
		{"upstream_429", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error"}}`))
		}, http.StatusTooManyRequests},
		{"upstream_500", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"boom","type":"server_error"}}`))
		}, 0},
		{"upstream_401", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bad key","type":"invalid_request_error"}}`))
		}, 0},
		{"malformed_json", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{not valid json`))
		}, 0},
		{"empty_200", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
		}, 0},
		{"conn_reset", func(w http.ResponseWriter, _ *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				return
			}
			if tcp, ok := conn.(*net.TCPConn); ok {
				_ = tcp.SetLinger(0)
			}
			_ = conn.Close()
		}, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(tc.handler)
			defer upstream.Close()
			engine := chaosEngine(t, upstream.URL, reliability.NewManager(reliability.Config{}, nil))

			w := chatRequest(engine)
			if w.Code < http.StatusBadRequest {
				t.Fatalf("fault %s produced non-error status %d", tc.name, w.Code)
			}
			if tc.wantStatus != 0 && w.Code != tc.wantStatus {
				t.Fatalf("fault %s status = %d, want %d", tc.name, w.Code, tc.wantStatus)
			}
			body := w.Body.String()
			if !strings.Contains(body, `"error"`) || !strings.Contains(body, `"type"`) {
				t.Fatalf("fault %s did not return a well-formed error envelope: %s", tc.name, body)
			}
		})
	}

	time.Sleep(200 * time.Millisecond)
	runtime.GC()
	if after := runtime.NumGoroutine(); after > before+25 {
		t.Fatalf("possible goroutine leak across fault matrix: before=%d after=%d", before, after)
	}
}

// A provider that keeps failing is left alone for a while.
func TestChaosFlappingUpstreamTripsBreaker(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom","type":"server_error"}}`))
	}))
	defer upstream.Close()
	manager := reliability.NewManager(reliability.Config{Breaker: reliability.BreakerConfig{ErrorRate: 0.5, MinSamples: 5, OpenFor: time.Minute}}, nil)
	engine := chaosEngine(t, upstream.URL, manager)

	for range 12 {
		if response := chatRequest(engine); response.Code < http.StatusInternalServerError {
			t.Fatalf("response = %d %s", response.Code, response.Body)
		}
	}
	if !manager.Health("openai", "openai/gpt-6.2-sol").Refused {
		t.Fatal("the circuit is closed after a dozen failures")
	}
	before := calls.Load()
	response := chatRequest(engine)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"provider_unavailable"`) {
		t.Errorf("response of an open circuit = %d %s", response.Code, response.Body)
	}
	if calls.Load() != before {
		t.Error("the provider was called although its circuit is open")
	}
}
