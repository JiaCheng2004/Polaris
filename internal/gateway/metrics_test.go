package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	gwmetrics "github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
)

func TestMetricsRouteHonorsEnabledAndCustomPath(t *testing.T) {
	status := func(engine http.Handler, path string) (int, string) {
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return response.Code, response.Body.String()
	}
	cfg := testConfig(t)
	cfg.Observability.Metrics.Enabled = false
	if got, _ := status(newGateway(t, Dependencies{Config: cfg}), "/metrics"); got != http.StatusNotFound {
		t.Errorf("GET /metrics = %d although metrics are disabled", got)
	}

	cfg = testConfig(t)
	cfg.Observability.Metrics.Enabled = true
	cfg.Observability.Metrics.Path = "/prometheus"
	engine := bareGateway(t, Dependencies{Config: cfg})
	if got, _ := status(engine, "/metrics"); got != http.StatusNotFound {
		t.Errorf("GET /metrics = %d although the metrics have another path", got)
	}
	if got, body := status(engine, "/prometheus"); got != http.StatusOK || !strings.Contains(body, "polaris_requests_total") {
		t.Errorf("GET /prometheus = %d %.200s", got, body)
	}
}

func TestMetricsCaptureFailoverAndRateLimit(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error","code":"provider_rate_limit"}}`))
	}))
	defer primary.Close()

	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1744329600,"model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"Fallback"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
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
			RateLimit:     "2/min",
			AllowedModels: []string{"openai/*", "deepseek/*"},
		},
	}
	cfg.Routing.Fallbacks = []config.FallbackRule{
		{
			From: "openai/gpt-6.2-sol",
			To:   []string{"deepseek/deepseek-chat"},
		},
	}

	recorder := gwmetrics.NewRecorder()
	engine := newGateway(t, Dependencies{
		Config:  cfg,
		Metrics: recorder,
	})

	chatBody := strings.NewReader(`{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"Hello"}]}`)
	chatReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", chatBody)
	chatReq.Header.Set("Authorization", "Bearer secret")
	chatReq.Header.Set("Content-Type", "application/json")
	chatRes := httptest.NewRecorder()
	engine.ServeHTTP(chatRes, chatReq)
	if chatRes.Code != http.StatusOK {
		t.Fatalf("expected chat completion 200, got %d body=%s", chatRes.Code, chatRes.Body.String())
	}

	modelsReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	modelsReq.Header.Set("Authorization", "Bearer secret")
	modelsRes := httptest.NewRecorder()
	engine.ServeHTTP(modelsRes, modelsReq)
	if modelsRes.Code != http.StatusOK {
		t.Fatalf("expected first models request 200, got %d body=%s", modelsRes.Code, modelsRes.Body.String())
	}

	limitedReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	limitedReq.Header.Set("Authorization", "Bearer secret")
	limitedRes := httptest.NewRecorder()
	engine.ServeHTTP(limitedRes, limitedReq)
	if limitedRes.Code != http.StatusTooManyRequests {
		t.Fatalf("expected second models request to hit rate limit, got %d body=%s", limitedRes.Code, limitedRes.Body.String())
	}

	metricsRes := httptest.NewRecorder()
	engine.ServeHTTP(metricsRes, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if metricsRes.Code != http.StatusOK {
		t.Fatalf("expected metrics 200, got %d body=%s", metricsRes.Code, metricsRes.Body.String())
	}
	body := metricsRes.Body.String()

	if !strings.Contains(body, `polaris_requests_total{modality="chat",operation="chat_completions",provider="deepseek",status="200"} 1`) {
		t.Fatalf("expected request counter for fallback-served chat, got %s", body)
	}
	if !strings.Contains(body, `polaris_tokens_total{direction="output",modality="chat",operation="chat_completions",provider="deepseek",token_source="provider_reported"} 5`) {
		t.Fatalf("expected token counter with provenance for fallback-served chat, got %s", body)
	}
	if !strings.Contains(body, `polaris_provider_errors_total{error_type="rate_limit_error",provider="openai"} 1`) {
		t.Fatalf("expected provider error counter for primary failure, got %s", body)
	}
	if !strings.Contains(body, `polaris_failovers_total{from_provider="openai",operation="chat_completions",to_provider="deepseek"} 1`) {
		t.Fatalf("expected failover counter, got %s", body)
	}
	if !strings.Contains(body, `polaris_rate_limit_hits_total{operation="requests"} 1`) {
		t.Fatalf("expected rate limit counter, got %s", body)
	}
}

func TestMetricsActiveStreamsGaugeTracksInFlightStreams(t *testing.T) {
	streamStarted := make(chan struct{})
	releaseStream := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(releaseStream)
		})
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1744329600,\"model\":\"gpt-6.2-sol\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"almost \"},\"finish_reason\":null}]}\n\n"))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(streamStarted)
		<-releaseStream
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1744329600,\"model\":\"gpt-6.2-sol\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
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
			AllowedModels: []string{"openai/*"},
		},
	}

	recorder := gwmetrics.NewRecorder()
	engine := newGateway(t, Dependencies{
		Config:  cfg,
		Metrics: recorder,
	})

	server := httptest.NewServer(engine)
	defer server.Close()
	defer release()

	client := server.Client()
	streamDone := make(chan string, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"openai/gpt-6.2-sol","stream":true,"messages":[{"role":"user","content":"Hello"}]}`))
		if err != nil {
			streamDone <- err.Error()
			return
		}
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			streamDone <- err.Error()
			return
		}
		defer func() {
			_ = resp.Body.Close()
		}()
		payload, err := io.ReadAll(resp.Body)
		if err != nil {
			streamDone <- err.Error()
			return
		}
		streamDone <- string(payload)
	}()

	select {
	case <-streamStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream to start")
	}

	readMetrics := func() string {
		t.Helper()

		metricsResp, err := client.Get(server.URL + "/metrics")
		if err != nil {
			t.Fatalf("GET /metrics error = %v", err)
		}
		bodyBytes, err := io.ReadAll(metricsResp.Body)
		if closeErr := metricsResp.Body.Close(); closeErr != nil {
			t.Fatalf("close metrics body: %v", closeErr)
		}
		if err != nil {
			t.Fatalf("read metrics body: %v", err)
		}
		return string(bodyBytes)
	}
	waitForMetric := func(expected string) string {
		t.Helper()

		deadline := time.Now().Add(2 * time.Second)
		var body string
		for {
			body = readMetrics()
			if strings.Contains(body, expected) {
				return body
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected metrics to contain %q, got %s", expected, body)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	waitForMetric(`polaris_active_streams{modality="chat",operation="chat_completions",provider="openai"} 1`)

	release()

	select {
	case payload := <-streamDone:
		if !strings.Contains(payload, "data: [DONE]") {
			t.Fatalf("expected completed stream payload, got %s", payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream completion")
	}

	waitForMetric(`polaris_active_streams{modality="chat",operation="chat_completions",provider="openai"} 0`)
}

func containsStructuredLogLine(logs string, needles ...string) bool {
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		matched := true
		for _, needle := range needles {
			if !strings.Contains(line, needle) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}
