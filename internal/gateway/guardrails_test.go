package gateway

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
)

func guardrailEngine(t *testing.T, upstreamJSON string, policies []config.GuardrailPolicyConfig) (http.Handler, *int) {
	t.Helper()
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(upstreamJSON))
	}))
	t.Cleanup(upstream.Close)

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{"openai": upstream.URL + "/v1"})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{Name: "k", KeyHash: middleware.HashAPIKey("secret"), RateLimit: "1000000/min", AllowedModels: []string{"openai/*"}},
	}
	cfg.Guardrails = config.GuardrailsConfig{Enabled: true, Policies: policies}

	return newGateway(t, Dependencies{Config: cfg}), &calls
}

func guardrailChat(engine http.Handler, content string) *httptest.ResponseRecorder {
	body := `{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"` + content + `"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func TestGuardrailsBlockRequest(t *testing.T) {
	okJSON := `{"id":"c","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	engine, calls := guardrailEngine(t, okJSON, []config.GuardrailPolicyConfig{
		{Name: "block-pii", Phase: "request", Action: "block", Detectors: map[string]config.GuardrailDetectorConfig{"pii": {}}},
	})
	w := guardrailChat(engine, "my email is alice@example.com please help")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("blocked request status = %d, want 400 (body=%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "guardrail_blocked") {
		t.Fatalf("body missing guardrail_blocked: %s", w.Body.String())
	}
	if *calls != 0 {
		t.Fatalf("provider called %d times on a blocked request, want 0", *calls)
	}
}

func TestGuardrailsBlockEveryConversationInterface(t *testing.T) {
	okJSON := `{"id":"c","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	engine, calls := guardrailEngine(t, okJSON, []config.GuardrailPolicyConfig{
		{Name: "block-pii", Phase: "request", Action: "block", Detectors: map[string]config.GuardrailDetectorConfig{"pii": {}}},
	})

	tests := []struct {
		name string
		path string
		body string
	}{
		{name: "responses", path: "/v1/responses", body: `{"model":"openai/gpt-6.2-sol","input":"contact alice@example.com"}`},
		{name: "messages", path: "/v1/messages", body: `{"model":"openai/gpt-6.2-sol","max_tokens":128,"messages":[{"role":"user","content":"contact alice@example.com"}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer secret")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "guardrail_blocked") {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
		})
	}
	if *calls != 0 {
		t.Fatalf("provider called %d times for blocked conversation requests, want 0", *calls)
	}
}

func TestGuardrailsRedactResponse(t *testing.T) {
	leakyJSON := `{"id":"c","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"You can reach Bob at bob@example.com anytime"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	engine, _ := guardrailEngine(t, leakyJSON, []config.GuardrailPolicyConfig{
		{Name: "redact-pii", Phase: "response", Action: "redact", Detectors: map[string]config.GuardrailDetectorConfig{"pii": {Types: []string{"email"}}}},
	})
	w := guardrailChat(engine, "what is bob's email")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "bob@example.com") {
		t.Fatalf("response leaked email despite redact policy: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "[REDACTED:pii.email]") {
		t.Fatalf("response not redacted: %s", w.Body.String())
	}
}

func TestGuardrailsRedactEveryUnaryConversationInterface(t *testing.T) {
	leakyJSON := `{"id":"c","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"You can reach Bob at bob@example.com anytime"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	engine, _ := guardrailEngine(t, leakyJSON, []config.GuardrailPolicyConfig{
		{Name: "redact-pii", Phase: "response", Action: "redact", Detectors: map[string]config.GuardrailDetectorConfig{"pii": {Types: []string{"email"}}}},
	})

	tests := []struct {
		name string
		path string
		body string
	}{
		{name: "responses", path: "/v1/responses", body: `{"model":"openai/gpt-6.2-sol","input":"find Bob"}`},
		{name: "messages", path: "/v1/messages", body: `{"model":"openai/gpt-6.2-sol","max_tokens":128,"messages":[{"role":"user","content":"find Bob"}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer secret")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "bob@example.com") || !strings.Contains(w.Body.String(), "[REDACTED:pii.email]") {
				t.Fatalf("response was not safely redacted: %s", w.Body.String())
			}
		})
	}
}

func TestGuardrailsStreamRedact(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		// The email is built up across chunk boundaries.
		for _, part := range []string{"Reach ", "bob@", "example", ".com", " now"} {
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1744329600,\"model\":\"gpt-6.2-sol\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", part)
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = fmt.Fprint(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1744329600,\"model\":\"gpt-6.2-sol\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":5,\"total_tokens\":6}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{"openai": upstream.URL + "/v1"})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{Name: "k", KeyHash: middleware.HashAPIKey("secret"), RateLimit: "1000000/min", AllowedModels: []string{"openai/*"}},
	}
	cfg.Guardrails = config.GuardrailsConfig{Enabled: true, Policies: []config.GuardrailPolicyConfig{
		{Name: "redact-pii", Phase: "response", Action: "redact", Detectors: map[string]config.GuardrailDetectorConfig{"pii": {Types: []string{"email"}}}},
	}}

	engine := newGateway(t, Dependencies{Config: cfg})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"openai/gpt-6.2-sol","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)

	body := res.Body.String()
	if strings.Contains(body, "bob@example.com") {
		t.Fatalf("streamed response leaked email across chunk boundaries: %s", body)
	}
	if !strings.Contains(body, "[REDACTED:pii.email]") {
		t.Fatalf("streamed response not redacted: %s", body)
	}
}

func TestGuardrailsStreamRedactEveryCompatibilityInterface(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, part := range []string{"Reach ", "bob@", "example", ".com", " now"} {
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1744329600,\"model\":\"gpt-6.2-sol\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", part)
		}
		_, _ = fmt.Fprint(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1744329600,\"model\":\"gpt-6.2-sol\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":5,\"total_tokens\":6}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{"openai": upstream.URL + "/v1"})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{Name: "k", KeyHash: middleware.HashAPIKey("secret"), RateLimit: "1000000/min", AllowedModels: []string{"openai/*"}},
	}
	cfg.Guardrails = config.GuardrailsConfig{Enabled: true, Policies: []config.GuardrailPolicyConfig{
		{Name: "redact-pii", Phase: "response", Action: "redact", Detectors: map[string]config.GuardrailDetectorConfig{"pii": {Types: []string{"email"}}}},
	}}
	engine := newGateway(t, Dependencies{Config: cfg})

	tests := []struct {
		name string
		path string
		body string
	}{
		{name: "responses", path: "/v1/responses", body: `{"model":"openai/gpt-6.2-sol","stream":true,"input":"hello"}`},
		{name: "messages", path: "/v1/messages", body: `{"model":"openai/gpt-6.2-sol","max_tokens":128,"stream":true,"messages":[{"role":"user","content":"hello"}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer secret")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			body := w.Body.String()
			if strings.Contains(body, "bob@example.com") || !strings.Contains(body, "[REDACTED:pii.email]") {
				t.Fatalf("stream was not safely redacted: %s", body)
			}
		})
	}
}

func TestGuardrailsObserveDoesNotAlter(t *testing.T) {
	leakyJSON := `{"id":"c","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"reach bob@example.com"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	engine, _ := guardrailEngine(t, leakyJSON, []config.GuardrailPolicyConfig{
		{Name: "obs-pii", Phase: "both", Action: "observe", Detectors: map[string]config.GuardrailDetectorConfig{"pii": {}}},
	})
	w := guardrailChat(engine, "hello")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "bob@example.com") {
		t.Fatalf("observe altered/blocked the response: %d %s", w.Code, w.Body.String())
	}
}
