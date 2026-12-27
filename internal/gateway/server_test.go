package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
)

func TestHealthReadyAndModelsEndpoints(t *testing.T) {
	cfg := testConfig(t)
	engine := newGateway(t, Dependencies{Config: cfg})

	health := httptest.NewRecorder()
	engine.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/health", nil))
	if health.Code != http.StatusOK {
		t.Fatalf("expected /health 200, got %d", health.Code)
	}

	ready := httptest.NewRecorder()
	engine.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if ready.Code != http.StatusOK {
		t.Fatalf("expected /ready 200, got %d body=%s", ready.Code, ready.Body.String())
	}

	models := httptest.NewRecorder()
	engine.ServeHTTP(models, httptest.NewRequest(http.MethodGet, "/v1/models?include_aliases=true", nil))
	if models.Code != http.StatusOK {
		t.Fatalf("expected /v1/models 200, got %d body=%s", models.Code, models.Body.String())
	}

	var response struct {
		Object string `json:"object"`
		Data   []struct {
			ID              string   `json:"id"`
			Aliases         []string `json:"aliases"`
			CapabilityFlags struct {
				Chat      bool `json:"chat"`
				Streaming bool `json:"streaming"`
			} `json:"capability_flags"`
			Lifecycle struct {
				Enabled   bool   `json:"enabled"`
				Stability string `json:"stability"`
			} `json:"lifecycle"`
			Billing *struct {
				BillingMode string `json:"billing_mode"`
				Unit        string `json:"unit"`
				TieredRates []struct {
					Rates map[string]float64 `json:"rates"`
				} `json:"tiered_rates"`
			} `json:"billing"`
			ResolvesTo string `json:"resolves_to"`
		} `json:"data"`
		Routing struct {
			Defaults map[string]struct {
				Alias string `json:"alias"`
				Model string `json:"model"`
			} `json:"defaults"`
		} `json:"routing"`
	}
	if err := json.Unmarshal(models.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode models response: %v", err)
	}
	if response.Object != "list" {
		t.Fatalf("expected object=list, got %q", response.Object)
	}
	ids := make([]string, 0, len(response.Data))
	var openAIModel *struct {
		ID              string   `json:"id"`
		Aliases         []string `json:"aliases"`
		CapabilityFlags struct {
			Chat      bool `json:"chat"`
			Streaming bool `json:"streaming"`
		} `json:"capability_flags"`
		Lifecycle struct {
			Enabled   bool   `json:"enabled"`
			Stability string `json:"stability"`
		} `json:"lifecycle"`
		Billing *struct {
			BillingMode string `json:"billing_mode"`
			Unit        string `json:"unit"`
			TieredRates []struct {
				Rates map[string]float64 `json:"rates"`
			} `json:"tiered_rates"`
		} `json:"billing"`
		ResolvesTo string `json:"resolves_to"`
	}
	for i := range response.Data {
		item := &response.Data[i]
		ids = append(ids, item.ID)
		if item.ID == "openai/gpt-6.2-sol" {
			openAIModel = item
		}
	}
	for _, expected := range []string{"openai/gpt-6.2-sol", "default-chat", "gpt-6.2-sol"} {
		if !slices.Contains(ids, expected) {
			t.Fatalf("expected model id %q in response, got %v", expected, ids)
		}
	}
	if openAIModel == nil {
		t.Fatal("expected openai/gpt-6.2-sol metadata")
	}
	if !openAIModel.CapabilityFlags.Chat || !openAIModel.CapabilityFlags.Streaming || !openAIModel.Lifecycle.Enabled {
		t.Fatalf("unexpected model metadata %#v", openAIModel)
	}
	if !slices.Contains(openAIModel.Aliases, "default-chat") || response.Routing.Defaults["chat"].Model != "openai/gpt-6.2-sol" {
		t.Fatalf("expected default chat routing metadata, model=%#v routing=%#v", openAIModel, response.Routing)
	}
	if billing := openAIModel.Billing; billing == nil || billing.Unit != "token" || len(billing.TieredRates) != 2 || billing.TieredRates[0].Rates["input_per_mtok"] == 0 {
		t.Fatalf("expected pricing metadata, got %#v", openAIModel.Billing)
	}

	capabilities := httptest.NewRecorder()
	engine.ServeHTTP(capabilities, httptest.NewRequest(http.MethodGet, "/v1/model-capabilities", nil))
	if capabilities.Code != http.StatusOK {
		t.Fatalf("expected /v1/model-capabilities 200, got %d body=%s", capabilities.Code, capabilities.Body.String())
	}
	var capabilitiesResponse struct {
		Object string `json:"object"`
	}
	if err := json.Unmarshal(capabilities.Body.Bytes(), &capabilitiesResponse); err != nil {
		t.Fatalf("decode model-capabilities response: %v", err)
	}
	if capabilitiesResponse.Object != "model_capabilities.list" {
		t.Fatalf("expected object=model_capabilities.list, got %q", capabilitiesResponse.Object)
	}
}

func TestProductionOperationalEndpointsUseInternalAdminListener(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Deployment.Profile = config.DeploymentProduction
	cfg.Observability.Metrics.ListenAddress = "127.0.0.1:19090"
	appStore := testSQLiteStore(t)
	registry, _, err := provider.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dependencies := Dependencies{
		Config: cfg, Persistence: NewProductionPersistence(appStore), Cache: cache.NewMemory(), Registry: registry,
	}
	public, err := NewEngine(dependencies)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/ready", cfg.Observability.Metrics.Path} {
		response := httptest.NewRecorder()
		public.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("public %s status = %d, want 404", path, response.Code)
		}
	}

	admin, err := NewAdminHTTPServer(dependencies)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/ready", cfg.Observability.Metrics.Path} {
		response := httptest.NewRecorder()
		admin.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("admin %s status = %d body=%s", path, response.Code, response.Body.String())
		}
	}
	compressed := httptest.NewRequest(http.MethodGet, "/ready", strings.NewReader("compressed"))
	compressed.Header.Set("Content-Encoding", "gzip")
	response := httptest.NewRecorder()
	admin.Handler.ServeHTTP(response, compressed)
	if response.Code != http.StatusUnsupportedMediaType || !strings.Contains(response.Body.String(), "unsupported_content_encoding") {
		t.Fatalf("compressed admin request response = %d %s", response.Code, response.Body.String())
	}
}

func TestStaticAuthAndRateLimit(t *testing.T) {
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

	engine := newGateway(t, Dependencies{Config: cfg})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("expected unauthorized without bearer token, got %d", res.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer secret")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected first authorized request 200, got %d body=%s", res.Code, res.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer secret")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusTooManyRequests {
		t.Fatalf("expected second authorized request 429, got %d body=%s", res.Code, res.Body.String())
	}
}

func TestGatewayRejectsOversizedRequestBody(t *testing.T) {
	cfg := testConfig(t)
	cfg.Server.MaxBodyBytes = 16
	engine := newGateway(t, Dependencies{Config: cfg})

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"default-chat","input":"this body is too large"}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected oversized body 413, got %d body=%s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `"request_body_too_large"`) {
		t.Fatalf("expected request_body_too_large error, got %s", res.Body.String())
	}
}

func TestCORSAllowsConfiguredLocalhostOrigins(t *testing.T) {
	cfg := testConfig(t)
	cfg.Server.CORS = config.DefaultCORSConfig()
	engine := newGateway(t, Dependencies{Config: cfg})

	req := httptest.NewRequest(http.MethodOptions, "/v1/models", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	req.Header.Set("Access-Control-Request-Method", "GET")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusNoContent {
		t.Fatalf("expected preflight 204, got %d body=%s", res.Code, res.Body.String())
	}
	if got := res.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("expected localhost CORS origin, got %q", got)
	}

	req = httptest.NewRequest(http.MethodOptions, "/v1/models", nil)
	req.Header.Set("Origin", "https://example.com")
	req.Header.Set("Access-Control-Request-Method", "GET")
	res = httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("expected disallowed preflight 403, got %d body=%s", res.Code, res.Body.String())
	}
}

func TestModelsEndpointIncludesModalityMetadata(t *testing.T) {
	cfg := testConfig(t)
	cfg.Providers["openai"] = config.ProviderConfig{
		APIKey:  "sk-openai",
		BaseURL: "https://api.openai.com/v1",
		Timeout: time.Minute,
		Models: map[string]config.ModelConfig{
			"gpt-6.2-sol": {
				Modality:     modality.ModalityChat,
				Capabilities: []modality.Capability{modality.CapabilityStreaming},
			},
			"text-embedding-3-small": {
				Modality:   modality.ModalityEmbed,
				Dimensions: 1536,
			},
			"gpt-image-2.6-flare": {
				Modality:      modality.ModalityImage,
				Capabilities:  []modality.Capability{modality.CapabilityGeneration, modality.CapabilityEditing},
				OutputFormats: []string{"png"},
			},
			"speech-model": {
				Modality:     modality.ModalityVoice,
				Capabilities: []modality.Capability{modality.CapabilityTTS},
				Voices:       []string{"nova"},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	res := httptest.NewRecorder()
	engine.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("expected /v1/models 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Data []provider.Model `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode models response: %v", err)
	}

	models := map[string]provider.Model{}
	for _, model := range response.Data {
		models[model.ID] = model
	}
	if models["openai/text-embedding-3-small"].Dimensions != 1536 {
		t.Fatalf("expected embedding dimensions metadata, got %#v", models["openai/text-embedding-3-small"])
	}
	if len(models["openai/gpt-image-2.6-flare"].OutputFormats) != 1 || models["openai/gpt-image-2.6-flare"].OutputFormats[0] != "png" {
		t.Fatalf("expected image output formats metadata, got %#v", models["openai/gpt-image-2.6-flare"])
	}
	if len(models["openai/speech-model"].Voices) != 1 || models["openai/speech-model"].Voices[0] != "nova" {
		t.Fatalf("expected voice metadata, got %#v", models["openai/speech-model"])
	}
}
