package gateway

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestEmbeddingCacheHitPreservesUsageOutcome(t *testing.T) {
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		upstreamCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"object":"list",
			"data":[{"object":"embedding","index":0,"embedding":[0.1,0.2,0.3]}],
			"model":"text-embedding-3-small",
			"usage":{"prompt_tokens":8,"total_tokens":8,"source":"provider_reported"}
		}`))
	}))
	defer upstream.Close()

	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"openai/*"},
	}}
	cfg.Cache.ResponseCache.Enabled = true
	cfg.Cache.ResponseCache.TTL = time.Hour
	cfg.Cache.ResponseCache.MaxEntriesPerModel = 10
	cfg.Routing.Aliases = map[string]string{
		"default-embed": "openai/text-embedding-3-small",
	}
	cfg.Providers["openai"] = config.ProviderConfig{
		APIKey:  "sk-openai",
		BaseURL: upstream.URL + "/v1",
		Timeout: time.Second,
		Models: map[string]config.ModelConfig{
			"text-embedding-3-small": {
				Modality:   modality.ModalityEmbed,
				Dimensions: 1536,
			},
		},
	}

	sqliteStore := testSQLiteStore(t)
	requestLogger := store.NewAsyncRequestLogger(sqliteStore, slog.New(slog.NewTextHandler(io.Discard, nil)), store.NewLoggerConfig(10, 5*time.Millisecond))
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	engine := newGateway(t, Dependencies{
		Config:        cfg,
		Logger:        logger,
		Persistence:   NewEvaluationPersistence(sqliteStore),
		RequestLogger: requestLogger,
	})

	for i, want := range []string{"miss", "hit"} {
		req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"default-embed","input":"cache me"}`))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		engine.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("request %d: expected 200, got %d body=%s", i+1, res.Code, res.Body.String())
		}
		if got := res.Header().Get("X-Polaris-Cache"); got != want {
			t.Fatalf("request %d: expected X-Polaris-Cache=%s, got %q", i+1, want, got)
		}
	}
	if upstreamCalls != 1 {
		t.Fatalf("expected one upstream call, got %d", upstreamCalls)
	}

	if err := requestLogger.Close(context.Background()); err != nil {
		t.Fatalf("requestLogger.Close() error = %v", err)
	}

	usage, err := sqliteStore.GetUsage(context.Background(), store.UsageFilter{Modality: modality.ModalityEmbed})
	if err != nil {
		t.Fatalf("GetUsage() error = %v", err)
	}
	if usage.TotalRequests != 2 || usage.TotalTokens != 16 {
		t.Fatalf("expected cached embed usage to count both requests, got %#v", usage)
	}
	if !containsStructuredLogLine(logBuf.String(), `"cache_status":"hit"`, `"token_source":"provider_reported"`, `"model":"openai/text-embedding-3-small"`) {
		t.Fatalf("expected cache-hit structured log with provider_reported token source, got logs:\n%s", logBuf.String())
	}
}

func TestSemanticChatCacheHitPreservesUsageOutcome(t *testing.T) {
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/embeddings" {
			_, _ = w.Write([]byte(fixedEmbeddingResponse))
			return
		}
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		upstreamCalls++
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-cache",
			"object":"chat.completion",
			"created":1744329600,
			"model":"gpt-6.2-sol",
			"choices":[{"index":0,"message":{"role":"assistant","content":"Cached hello"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13,"source":"provider_reported"}
		}`))
	}))
	defer upstream.Close()

	cfg := testConfigWithOpenAIBaseURL(t, upstream.URL+"/v1")
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"openai/*"},
	}}
	cfg.Cache.ResponseCache.Enabled = true
	cfg.Cache.ResponseCache.TTL = time.Hour
	cfg.Cache.ResponseCache.SimilarityThreshold = 0.95
	cfg.Cache.ResponseCache.MaxEntriesPerModel = 10
	enableSemanticCacheForTest(cfg)

	sqliteStore := testSQLiteStore(t)
	requestLogger := store.NewAsyncRequestLogger(sqliteStore, slog.New(slog.NewTextHandler(io.Discard, nil)), store.NewLoggerConfig(10, 5*time.Millisecond))
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	engine := newGateway(t, Dependencies{
		Config:        cfg,
		Logger:        logger,
		Persistence:   NewEvaluationPersistence(sqliteStore),
		RequestLogger: requestLogger,
	})

	requests := []string{
		`{"model":"default-chat","temperature":0,"messages":[{"role":"user","content":"Hello, Polaris!"}]}`,
		`{"model":"default-chat","temperature":0,"messages":[{"role":"user","content":"hello polaris"}]}`,
	}
	for i, body := range requests {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		engine.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("request %d: expected 200, got %d body=%s", i+1, res.Code, res.Body.String())
		}
		want := "miss"
		if i == 1 {
			want = "hit-semantic"
		}
		if got := res.Header().Get("X-Polaris-Cache"); got != want {
			t.Fatalf("request %d: expected X-Polaris-Cache=%s, got %q", i+1, want, got)
		}
	}
	if upstreamCalls != 1 {
		t.Fatalf("expected one upstream call, got %d", upstreamCalls)
	}

	if err := requestLogger.Close(context.Background()); err != nil {
		t.Fatalf("requestLogger.Close() error = %v", err)
	}

	usage, err := sqliteStore.GetUsage(context.Background(), store.UsageFilter{Modality: modality.ModalityChat})
	if err != nil {
		t.Fatalf("GetUsage() error = %v", err)
	}
	if usage.TotalRequests != 2 || usage.TotalTokens != 26 {
		t.Fatalf("expected cached chat usage to count both requests, got %#v", usage)
	}
	if !containsStructuredLogLine(logBuf.String(), `"cache_status":"hit-semantic"`, `"token_source":"provider_reported"`, `"model":"openai/gpt-6.2-sol"`) {
		t.Fatalf("expected cache-hit structured log with provider_reported token source, got logs:\n%s", logBuf.String())
	}
}

// enableSemanticCacheForTest turns on the embedding semantic cache and registers
// the embedding model on the openai provider.
func enableSemanticCacheForTest(cfg *config.Config) {
	op := cfg.Providers["openai"]
	if op.Models == nil {
		op.Models = map[string]config.ModelConfig{}
	}
	op.Models["text-embedding-3-small"] = config.ModelConfig{Modality: modality.ModalityEmbed}
	cfg.Providers["openai"] = op
	cfg.Cache.ResponseCache.Semantic = config.SemanticCacheConfig{
		Enabled: true, EmbeddingModel: "openai/text-embedding-3-small", MaxTurns: 4, MaxTemperature: 0.3,
	}
}

// fixedEmbeddingResponse is a semantic-cache embedding reply where every input
// maps to the same vector, so any second request is a guaranteed hit.
const fixedEmbeddingResponse = `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[1.0,0.0,0.0,0.0]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":1,"total_tokens":1}}`

func TestSemanticCacheHitE2E(t *testing.T) {
	chatCalls := 0
	chatJSON := `{"id":"c","object":"chat.completion","created":1744329600,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"four"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "embeddings") {
			// Fixed vector: any query embeds identically, so the second (differently
			// worded) request is a guaranteed semantic hit.
			_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[1.0,0.0,0.0,0.0]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":1,"total_tokens":1}}`))
			return
		}
		chatCalls++
		_, _ = w.Write([]byte(chatJSON))
	}))
	defer upstream.Close()

	cfg := testConfigWithProviderBaseURLs(t, map[string]string{"openai": upstream.URL + "/v1"})
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{
		{Name: "k", KeyHash: middleware.HashAPIKey("secret"), RateLimit: "1000000/min", AllowedModels: []string{"openai/*"}},
	}
	// Enable the embedding model used by the semantic cache.
	op := cfg.Providers["openai"]
	op.Models["text-embedding-3-small"] = config.ModelConfig{Modality: modality.ModalityEmbed}
	cfg.Providers["openai"] = op
	cfg.Cache.ResponseCache = config.ResponseCache{
		Enabled: true, TTL: time.Hour, MaxEntriesPerModel: 100, SimilarityThreshold: 0.9,
		Semantic: config.SemanticCacheConfig{Enabled: true, EmbeddingModel: "openai/text-embedding-3-small", MaxTurns: 4, MaxTemperature: 0.3},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	do := func(content string) *httptest.ResponseRecorder {
		body := `{"model":"openai/gpt-6.2-sol","temperature":0,"messages":[{"role":"user","content":"` + content + `"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w
	}

	w1 := do("what is 2+2")
	if w1.Code != http.StatusOK {
		t.Fatalf("first request status = %d body=%s", w1.Code, w1.Body.String())
	}
	w2 := do("compute two plus two please")
	if w2.Code != http.StatusOK {
		t.Fatalf("second request status = %d body=%s", w2.Code, w2.Body.String())
	}
	if chatCalls != 1 {
		t.Fatalf("chat provider called %d times, want 1 (2nd request should be a semantic hit)", chatCalls)
	}
	if got := w2.Header().Get("X-Polaris-Cache"); got != "hit-semantic" {
		t.Fatalf("2nd request X-Polaris-Cache = %q, want hit-semantic", got)
	}
	if !strings.Contains(w2.Body.String(), "four") {
		t.Fatalf("2nd request did not return the cached body: %s", w2.Body.String())
	}
}
