package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

func TestRuntimeSwapUpdatesAliasWithoutServerRestart(t *testing.T) {
	openAICalls := 0
	openAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openAICalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"OpenAI"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer openAI.Close()

	deepseekCalls := 0
	deepseek := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deepseekCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-2","object":"chat.completion","created":1744329600,"model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"DeepSeek"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer deepseek.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   openAI.URL + "/v1",
		"deepseek": deepseek.URL + "/v1",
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

	registry, _, err := provider.New(cfg)
	if err != nil {
		t.Fatalf("provider.New() error = %v", err)
	}
	runtimeHolder := gwruntime.NewHolder(cfg, registry)

	engine := newGateway(t, Dependencies{
		Config:   cfg,
		Registry: registry,
		Runtime:  runtimeHolder,
	})

	request := func() string {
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
		}
		if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return response.Model
	}

	if model := request(); model != "openai/gpt-6.2-sol" {
		t.Fatalf("expected initial alias to resolve to openai, got %q", model)
	}

	reloadedCfg := testConfigWithProviderBaseURLs(t, map[string]string{
		"openai":   openAI.URL + "/v1",
		"deepseek": deepseek.URL + "/v1",
	})
	reloadedCfg.Auth = cfg.Auth
	reloadedCfg.Routing.Aliases = map[string]string{
		"default-chat": "deepseek/deepseek-chat",
	}
	reloadedRegistry, _, err := provider.New(reloadedCfg)
	if err != nil {
		t.Fatalf("provider.New(reloaded) error = %v", err)
	}
	runtimeHolder.Swap(reloadedCfg, reloadedRegistry)

	if model := request(); model != "deepseek/deepseek-chat" {
		t.Fatalf("expected reloaded alias to resolve to deepseek, got %q", model)
	}
	if openAICalls != 1 || deepseekCalls != 1 {
		t.Fatalf("expected one request per provider after runtime swap, got openai=%d deepseek=%d", openAICalls, deepseekCalls)
	}
}

func TestRuntimeSwapUpdatesRateLimitWithoutServerRestart(t *testing.T) {
	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{
			Name:          "test-key",
			KeyHash:       middleware.HashAPIKey("secret"),
			RateLimit:     "1/min",
			AllowedModels: []string{"*"},
		},
	}

	registry, _, err := provider.New(cfg)
	if err != nil {
		t.Fatalf("provider.New() error = %v", err)
	}
	runtimeHolder := gwruntime.NewHolder(cfg, registry)

	engine := newGateway(t, Dependencies{
		Config:   cfg,
		Registry: registry,
		Runtime:  runtimeHolder,
	})

	request := func() int {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header.Set("Authorization", "Bearer secret")
		res := httptest.NewRecorder()
		engine.ServeHTTP(res, req)
		return res.Code
	}

	if status := request(); status != http.StatusOK {
		t.Fatalf("expected first request 200, got %d", status)
	}
	if status := request(); status != http.StatusTooManyRequests {
		t.Fatalf("expected second request 429, got %d", status)
	}

	reloadedCfg := testConfig(t)
	reloadedCfg.Auth.Mode = config.AuthModeStatic
	reloadedCfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{
			Name:          "test-key",
			KeyHash:       middleware.HashAPIKey("secret"),
			RateLimit:     "3/min",
			AllowedModels: []string{"*"},
		},
	}
	reloadedRegistry, _, err := provider.New(reloadedCfg)
	if err != nil {
		t.Fatalf("provider.New(reloaded) error = %v", err)
	}
	runtimeHolder.Swap(reloadedCfg, reloadedRegistry)

	if status := request(); status != http.StatusOK {
		t.Fatalf("expected third request to use reloaded limit and succeed, got %d", status)
	}
}
