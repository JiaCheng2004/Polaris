package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestChatCompletionAndUsageEndpoints(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		var payload struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode upstream payload: %v", err)
		}
		if payload.Model != "gpt-6.2-sol" {
			t.Fatalf("expected provider model gpt-6.2-sol, got %q", payload.Model)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-1",
			"object":"chat.completion",
			"created":1744329600,
			"model":"gpt-6.2-sol",
			"choices":[{"index":0,"message":{"role":"assistant","content":"Hello from Polaris"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}
		}`))
	}))
	defer upstream.Close()

	cfg := testConfigWithOpenAIBaseURL(t, upstream.URL+"/v1")
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{
			Name:          "test-key",
			KeyHash:       middleware.HashAPIKey("secret"),
			RateLimit:     "10/min",
			AllowedModels: []string{"*"},
		},
	}

	sqliteStore := testSQLiteStore(t)
	requestLogger := store.NewAsyncRequestLogger(sqliteStore, slog.New(slog.NewTextHandler(io.Discard, nil)), store.NewLoggerConfig(10, 5*time.Millisecond))

	engine := newGateway(t, Dependencies{
		Config:        cfg,
		Persistence:   NewEvaluationPersistence(sqliteStore),
		RequestLogger: requestLogger,
	})

	body := strings.NewReader(`{"model":"default-chat","messages":[{"role":"user","content":"Hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected chat completion 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Model string `json:"model"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode chat response: %v", err)
	}
	if response.Model != "openai/gpt-6.2-sol" {
		t.Fatalf("expected canonical model, got %q", response.Model)
	}
	if response.Usage.TotalTokens != 15 {
		t.Fatalf("expected total tokens 15, got %d", response.Usage.TotalTokens)
	}

	if err := requestLogger.Close(context.Background()); err != nil {
		t.Fatalf("requestLogger.Close() error = %v", err)
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/usage?group_by=model", nil)
	req.Header.Set("Authorization", "Bearer secret")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected usage endpoint 200, got %d body=%s", res.Code, res.Body.String())
	}

	var usage struct {
		TotalRequests int64 `json:"total_requests"`
		TotalTokens   int64 `json:"total_tokens"`
		ByModel       []struct {
			Model string `json:"model"`
		} `json:"by_model"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &usage); err != nil {
		t.Fatalf("decode usage response: %v", err)
	}
	if usage.TotalRequests != 1 || usage.TotalTokens != 15 {
		t.Fatalf("unexpected usage response %#v", usage)
	}
	if len(usage.ByModel) != 1 || usage.ByModel[0].Model != "openai/gpt-6.2-sol" {
		t.Fatalf("unexpected usage by_model %#v", usage.ByModel)
	}
}

func TestChatStreamingMidstreamError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1744329600,\"model\":\"gpt-6.2-sol\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Hel\"},\"finish_reason\":null}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"upstream exploded\"}}\n\n"))
	}))
	defer upstream.Close()

	cfg := testConfigWithOpenAIBaseURL(t, upstream.URL+"/v1")
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{
			Name:          "test-key",
			KeyHash:       middleware.HashAPIKey("secret"),
			RateLimit:     "10/min",
			AllowedModels: []string{"*"},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	body := strings.NewReader(`{"model":"openai/gpt-6.2-sol","stream":true,"messages":[{"role":"user","content":"Hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected streaming response status 200, got %d body=%s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `data: {"id":"chatcmpl-1"`) {
		t.Fatalf("expected first SSE chunk, got %s", res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `"type":"provider_error"`) {
		t.Fatalf("expected provider_error SSE frame, got %s", res.Body.String())
	}
	if !strings.Contains(res.Body.String(), "data: [DONE]") {
		t.Fatalf("expected DONE sentinel, got %s", res.Body.String())
	}
}

func TestChatCompletionFallbackAndUsageRecording(t *testing.T) {
	primaryCalls := 0
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls++
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error","code":"provider_rate_limit"}}`))
	}))
	defer primary.Close()

	fallbackCalls := 0
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackCalls++
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		var payload struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode fallback payload: %v", err)
		}
		if payload.Model != "deepseek-chat" {
			t.Fatalf("expected provider model deepseek-chat, got %q", payload.Model)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-1",
			"object":"chat.completion",
			"created":1744329600,
			"model":"deepseek-chat",
			"choices":[{"index":0,"message":{"role":"assistant","content":"Fallback hello"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}
		}`))
	}))
	defer fallback.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   primary.URL + "/v1",
		"deepseek": fallback.URL + "/v1",
	})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{
			Name:          "test-key",
			KeyHash:       middleware.HashAPIKey("secret"),
			RateLimit:     "10/min",
			AllowedModels: []string{"openai/*", "deepseek/*"},
		},
	}
	cfg.Routing.Fallbacks = []config.FallbackRule{
		{
			From: "openai/gpt-6.2-sol",
			To:   []string{"deepseek/deepseek-chat"},
		},
	}
	sqliteStore := testSQLiteStore(t)
	requestLogger := store.NewAsyncRequestLogger(sqliteStore, slog.New(slog.NewTextHandler(io.Discard, nil)), store.NewLoggerConfig(10, 5*time.Millisecond))

	engine := newGateway(t, Dependencies{
		Config:        cfg,
		Persistence:   NewEvaluationPersistence(sqliteStore),
		RequestLogger: requestLogger,
	})

	body := strings.NewReader(`{"model":"default-chat","messages":[{"role":"user","content":"Hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected chat completion 200, got %d body=%s", res.Code, res.Body.String())
	}
	if got := res.Header().Get("X-Polaris-Fallback"); got != "deepseek/deepseek-chat" {
		t.Fatalf("expected fallback header for deepseek, got %q", got)
	}
	if primaryCalls != 1 || fallbackCalls != 1 {
		t.Fatalf("expected 1 primary and 1 fallback call, got primary=%d fallback=%d", primaryCalls, fallbackCalls)
	}

	var response struct {
		Model string `json:"model"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode chat response: %v", err)
	}
	if response.Model != "deepseek/deepseek-chat" {
		t.Fatalf("expected fallback model, got %q", response.Model)
	}
	if response.Usage.TotalTokens != 18 {
		t.Fatalf("expected total tokens 18, got %d", response.Usage.TotalTokens)
	}

	if err := requestLogger.Close(context.Background()); err != nil {
		t.Fatalf("requestLogger.Close() error = %v", err)
	}

	usageReq := httptest.NewRequest(http.MethodGet, "/v1/usage?group_by=model", nil)
	usageReq.Header.Set("Authorization", "Bearer secret")
	usageRes := httptest.NewRecorder()
	engine.ServeHTTP(usageRes, usageReq)
	if usageRes.Code != http.StatusOK {
		t.Fatalf("expected usage endpoint 200, got %d body=%s", usageRes.Code, usageRes.Body.String())
	}

	var usage struct {
		ByModel []struct {
			Model string `json:"model"`
		} `json:"by_model"`
	}
	if err := json.Unmarshal(usageRes.Body.Bytes(), &usage); err != nil {
		t.Fatalf("decode usage response: %v", err)
	}
	if len(usage.ByModel) != 1 || usage.ByModel[0].Model != "deepseek/deepseek-chat" {
		t.Fatalf("expected usage to record fallback model, got %#v", usage.ByModel)
	}
}

func TestChatFallbackStopsAtFirstSuccess(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error","code":"provider_rate_limit"}}`))
	}))
	defer primary.Close()

	deepseekCalls := 0
	deepseek := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deepseekCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-1",
			"object":"chat.completion",
			"created":1744329600,
			"model":"deepseek-chat",
			"choices":[{"index":0,"message":{"role":"assistant","content":"DeepSeek won"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":8,"completion_tokens":4,"total_tokens":12}
		}`))
	}))
	defer deepseek.Close()

	xaiCalls := 0
	xai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		xaiCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-x","object":"chat.completion","created":1744329600,"model":"grok-4.7","choices":[{"index":0,"message":{"role":"assistant","content":"xAI should not be reached"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer xai.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   primary.URL + "/v1",
		"deepseek": deepseek.URL + "/v1",
		"xai":      xai.URL + "/v1",
	})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{
			Name:          "test-key",
			KeyHash:       middleware.HashAPIKey("secret"),
			RateLimit:     "10/min",
			AllowedModels: []string{"openai/*", "deepseek/*", "xai/*"},
		},
	}
	cfg.Routing.Fallbacks = []config.FallbackRule{
		{
			From: "openai/gpt-6.2-sol",
			To:   []string{"deepseek/deepseek-chat", "xai/grok-4.7"},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	body := strings.NewReader(`{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"Hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected chat completion 200, got %d body=%s", res.Code, res.Body.String())
	}
	if deepseekCalls != 1 || xaiCalls != 0 {
		t.Fatalf("expected first fallback only, got deepseek=%d xai=%d", deepseekCalls, xaiCalls)
	}
}

// TestSimulationDeadPrimaryBoundedLatency drives real traffic through the engine
// with the transport observer feeding the reliability manager: a slow-dead
// primary trips the breaker, after which requests skip it and latency is bounded
// (the P3 dead-primary-penalty proof).
func TestSimulationDeadPrimaryBoundedLatency(t *testing.T) {
	openai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(100 * time.Millisecond) // slow-dead: hangs then fails
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom","type":"server_error"}}`))
	}))
	defer openai.Close()

	deepseek := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"d","object":"chat.completion","created":1744329600,"model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer deepseek.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   openai.URL + "/v1",
		"deepseek": deepseek.URL + "/v1",
	})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{Name: "k", KeyHash: middleware.HashAPIKey("secret"), RateLimit: "1000000/min", AllowedModels: []string{"openai/*", "deepseek/*"}},
	}
	cfg.Routing.Fallbacks = []config.FallbackRule{
		{From: "openai/gpt-6.2-sol", To: []string{"deepseek/deepseek-chat"}},
	}

	mgr := reliability.NewManager(reliability.Config{Breaker: reliability.BreakerConfig{ErrorRate: 0.5, MinSamples: 8, OpenFor: time.Minute}}, nil)

	engine := newGateway(t, Dependencies{Config: cfg, Reliability: mgr})

	do := func() time.Duration {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"Hi"}]}`))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		start := time.Now()
		engine.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
		}
		return time.Since(start)
	}

	const n = 40
	var lat []time.Duration
	for range n {
		lat = append(lat, do())
	}

	// Once the breaker opens, the slow-dead primary is skipped: the tail of the
	// run must be fast (no 100ms primary hang).
	var maxTail time.Duration
	for _, d := range lat[n-15:] {
		if d > maxTail {
			maxTail = d
		}
	}
	if maxTail > 60*time.Millisecond {
		t.Fatalf("dead-primary penalty not bounded: max tail latency = %v (breaker-skip should keep it low)", maxTail)
	}
	if !mgr.Health("openai", "openai/gpt-6.2-sol").Refused {
		t.Fatal("breaker did not open under the dead-primary load")
	}
}

// report lets the manager see a call of a model.
func report(t *testing.T, manager *reliability.Manager, model string, status int, latency time.Duration) {
	t.Helper()
	providerName, _, _ := strings.Cut(model, "/")
	call, err := manager.Admit(providerName, model)
	if err != nil {
		return // The circuit is open already.
	}
	call.Finish(execution.Outcome{Status: status, Latency: latency})
}

func TestChatHedgingCutsTailLatency(t *testing.T) {
	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(500 * time.Millisecond) // slow tail
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"openai-slow"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer openaiSrv.Close()

	deepseekSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(10 * time.Millisecond) // fast
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"d","object":"chat.completion","created":1744329600,"model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"deepseek-fast"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer deepseekSrv.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   openaiSrv.URL + "/v1",
		"deepseek": deepseekSrv.URL + "/v1",
	})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{Name: "k", KeyHash: middleware.HashAPIKey("secret"), RateLimit: "1000000/min", AllowedModels: []string{"openai/*", "deepseek/*"}},
	}
	cfg.Routing.Fallbacks = []config.FallbackRule{
		{From: "openai/gpt-6.2-sol", To: []string{"deepseek/deepseek-chat"}},
	}
	cfg.Routing.Aliases = map[string]string{"routed-chat": "openai/gpt-6.2-sol"}
	cfg.Routing.Policies = []config.RoutePolicy{
		{Match: config.RouteMatch{Model: "openai/*"}, Hedge: config.HedgeConfig{DelayMs: 30, MaxExtra: 1}},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"routed-chat","messages":[{"role":"user","content":"Hi"}]}`))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	start := time.Now()
	engine.ServeHTTP(res, req)
	elapsed := time.Since(start)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	// The hedge fires deepseek after 30ms; it wins at ~40ms, far before the 500ms
	// slow primary, and its response is returned.
	if !strings.Contains(res.Body.String(), "deepseek-fast") {
		t.Fatalf("hedge did not return the fast winner: %s", res.Body.String())
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("hedged request took %v; should finish well before the 500ms tail", elapsed)
	}
}

func TestRoutingLeastLatencyPreservesExactAndReordersAlias(t *testing.T) {
	openaiCalls := 0
	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		openaiCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"openai"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer openaiSrv.Close()

	deepseekCalls := 0
	deepseekSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		deepseekCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"d","object":"chat.completion","created":1744329600,"model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"deepseek"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer deepseekSrv.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   openaiSrv.URL + "/v1",
		"deepseek": deepseekSrv.URL + "/v1",
	})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{Name: "k", KeyHash: middleware.HashAPIKey("secret"), RateLimit: "1000000/min", AllowedModels: []string{"openai/*", "deepseek/*"}},
	}
	cfg.Routing.Fallbacks = []config.FallbackRule{
		{From: "openai/gpt-6.2-sol", To: []string{"deepseek/deepseek-chat"}},
	}
	cfg.Routing.Aliases = map[string]string{"routed-chat": "openai/gpt-6.2-sol"}
	cfg.Routing.Policies = []config.RoutePolicy{
		{Match: config.RouteMatch{Model: "openai/*"}, Strategy: "least_latency"},
	}

	// Feed the manager: the primary (openai) is slow, the fallback (deepseek) fast.
	mgr := reliability.NewManager(reliability.Config{}, nil)
	for range 10 {
		report(t, mgr, "openai/gpt-6.2-sol", http.StatusOK, 500*time.Millisecond)
		report(t, mgr, "deepseek/deepseek-chat", http.StatusOK, 40*time.Millisecond)
	}

	engine := newGateway(t, Dependencies{Config: cfg, Reliability: mgr})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"Hi"}]}`))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	if deepseekCalls != 0 || openaiCalls != 1 {
		t.Fatalf("exact target routing: deepseek=%d openai=%d, want 0/1", deepseekCalls, openaiCalls)
	}

	aliasReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"routed-chat","messages":[{"role":"user","content":"Hi"}]}`))
	aliasReq.Header.Set("Authorization", "Bearer secret")
	aliasReq.Header.Set("Content-Type", "application/json")
	aliasRes := httptest.NewRecorder()
	engine.ServeHTTP(aliasRes, aliasReq)
	if aliasRes.Code != http.StatusOK {
		t.Fatalf("alias status = %d body=%s", aliasRes.Code, aliasRes.Body.String())
	}
	if deepseekCalls != 1 || openaiCalls != 1 {
		t.Fatalf("alias least_latency routing: deepseek=%d openai=%d, want 1/1", deepseekCalls, openaiCalls)
	}
}

func TestChatBreakerDemotesOpenPrimary(t *testing.T) {
	primaryCalls := 0
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		primaryCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"primary"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer primary.Close()

	deepseekCalls := 0
	deepseek := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		deepseekCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"d","object":"chat.completion","created":1744329600,"model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"fallback"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer deepseek.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   primary.URL + "/v1",
		"deepseek": deepseek.URL + "/v1",
	})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{Name: "k", KeyHash: middleware.HashAPIKey("secret"), RateLimit: "100/min", AllowedModels: []string{"openai/*", "deepseek/*"}},
	}
	cfg.Routing.Fallbacks = []config.FallbackRule{
		{From: "openai/gpt-6.2-sol", To: []string{"deepseek/deepseek-chat"}},
	}

	// Trip the OpenAI breaker before any request. The primary is otherwise healthy
	// (returns 200), so zero calls prove the open breaker demoted it before dispatch.
	mgr := reliability.NewManager(reliability.Config{Breaker: reliability.BreakerConfig{ErrorRate: 0.5, MinSamples: 5, OpenFor: time.Minute, HalfOpenProbes: 1}}, nil)
	for range 10 {
		report(t, mgr, "openai/gpt-6.2-sol", http.StatusInternalServerError, time.Millisecond)
	}

	engine := newGateway(t, Dependencies{
		Config:      cfg,
		Reliability: mgr,
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"Hi"}]}`))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	if primaryCalls != 0 {
		t.Fatalf("primary called %d times despite open breaker, want 0", primaryCalls)
	}
	if deepseekCalls != 1 {
		t.Fatalf("fallback called %d times, want 1", deepseekCalls)
	}
	if res.Header().Get("X-Polaris-Fallback") == "" {
		t.Fatal("expected X-Polaris-Fallback header on demoted-primary request")
	}
}

func TestChatFallbackExhaustionReturnsFinalRetryableError(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"primary limited","type":"rate_limit_error","code":"provider_rate_limit"}}`))
	}))
	defer primary.Close()

	deepseek := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"deepseek unavailable","type":"server_error","code":"provider_server_error"}}`))
	}))
	defer deepseek.Close()

	xai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"xai limited","type":"rate_limit_error","code":"provider_rate_limit"}}`))
	}))
	defer xai.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   primary.URL + "/v1",
		"deepseek": deepseek.URL + "/v1",
		"xai":      xai.URL + "/v1",
	})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{
			Name:          "test-key",
			KeyHash:       middleware.HashAPIKey("secret"),
			RateLimit:     "10/min",
			AllowedModels: []string{"openai/*", "deepseek/*", "xai/*"},
		},
	}
	cfg.Routing.Fallbacks = []config.FallbackRule{
		{
			From: "openai/gpt-6.2-sol",
			To:   []string{"deepseek/deepseek-chat", "xai/grok-4.7"},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	body := strings.NewReader(`{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"Hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusTooManyRequests {
		t.Fatalf("expected final retryable status 429, got %d body=%s", res.Code, res.Body.String())
	}
	// The provider's own words are for the log, not for the caller.
	if !strings.Contains(res.Body.String(), "xAI is rate limiting") || strings.Contains(res.Body.String(), "xai limited") {
		t.Fatalf("expected final fallback error body, got %s", res.Body.String())
	}
}

func TestChatDoesNotFallbackOnNonRetryableError(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad request","type":"invalid_request_error","code":"provider_bad_request"}}`))
	}))
	defer primary.Close()

	fallbackCalls := 0
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackCalls++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1744329600,"model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"should not happen"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer fallback.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   primary.URL + "/v1",
		"deepseek": fallback.URL + "/v1",
	})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{
			Name:          "test-key",
			KeyHash:       middleware.HashAPIKey("secret"),
			RateLimit:     "10/min",
			AllowedModels: []string{"openai/*", "deepseek/*"},
		},
	}
	cfg.Routing.Fallbacks = []config.FallbackRule{
		{
			From: "openai/gpt-6.2-sol",
			To:   []string{"deepseek/deepseek-chat"},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	body := strings.NewReader(`{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"Hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("expected bad request without fallback, got %d body=%s", res.Code, res.Body.String())
	}
	if fallbackCalls != 0 {
		t.Fatalf("expected no fallback attempts, got %d", fallbackCalls)
	}
}

func TestChatStreamingFallbackBeforeStreamStarts(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error","code":"provider_rate_limit"}}`))
	}))
	defer primary.Close()

	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1744329600,\"model\":\"deepseek-chat\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"},\"finish_reason\":null}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1744329600,\"model\":\"deepseek-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Fallback hello\"},\"finish_reason\":null}],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4,\"total_tokens\":13}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer fallback.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   primary.URL + "/v1",
		"deepseek": fallback.URL + "/v1",
	})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{
			Name:          "test-key",
			KeyHash:       middleware.HashAPIKey("secret"),
			RateLimit:     "10/min",
			AllowedModels: []string{"openai/*", "deepseek/*"},
		},
	}
	cfg.Routing.Fallbacks = []config.FallbackRule{
		{
			From: "openai/gpt-6.2-sol",
			To:   []string{"deepseek/deepseek-chat"},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	body := strings.NewReader(`{"model":"openai/gpt-6.2-sol","stream":true,"messages":[{"role":"user","content":"Hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected streaming response status 200, got %d body=%s", res.Code, res.Body.String())
	}
	if got := res.Header().Get("X-Polaris-Fallback"); got != "deepseek/deepseek-chat" {
		t.Fatalf("expected fallback header for deepseek, got %q", got)
	}
	if !strings.Contains(res.Body.String(), `"model":"deepseek/deepseek-chat"`) {
		t.Fatalf("expected fallback model in SSE body, got %s", res.Body.String())
	}
	if !strings.Contains(res.Body.String(), "Fallback hello") {
		t.Fatalf("expected fallback SSE content, got %s", res.Body.String())
	}
}

func TestChatAliasPermissionChecksResolvedModel(t *testing.T) {
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai": upstream.URL + "/v1",
	})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{
			Name:          "test-key",
			KeyHash:       middleware.HashAPIKey("secret"),
			RateLimit:     "10/min",
			AllowedModels: []string{"default-chat"},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	body := strings.NewReader(`{"model":"default-chat","messages":[{"role":"user","content":"Hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("expected alias request to be checked against canonical model, got %d body=%s", res.Code, res.Body.String())
	}
	if upstreamCalls != 0 {
		t.Fatalf("expected no upstream call on permission failure, got %d", upstreamCalls)
	}
}
