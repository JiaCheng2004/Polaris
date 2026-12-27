package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestEmbeddingsEndpointOpenAIAndUsage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		var payload struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode upstream payload: %v", err)
		}
		if payload.Model != "text-embedding-3-small" {
			t.Fatalf("expected provider model text-embedding-3-small, got %q", payload.Model)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"object":"list",
			"data":[{"object":"embedding","index":0,"embedding":[0.1,0.2,0.3]}],
			"model":"text-embedding-3-small",
			"usage":{"prompt_tokens":8,"total_tokens":8}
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

	engine := newGateway(t, Dependencies{
		Config:        cfg,
		Persistence:   NewEvaluationPersistence(sqliteStore),
		RequestLogger: requestLogger,
	})

	body := strings.NewReader(`{"model":"default-embed","input":"hello"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Model string `json:"model"`
		Usage struct {
			TotalTokens int    `json:"total_tokens"`
			Source      string `json:"source"`
		} `json:"usage"`
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode embed response: %v", err)
	}
	if response.Model != "openai/text-embedding-3-small" {
		t.Fatalf("expected canonical model, got %q", response.Model)
	}
	if response.Usage.TotalTokens != 8 {
		t.Fatalf("expected total tokens 8, got %d", response.Usage.TotalTokens)
	}
	if response.Usage.Source != "provider_reported" {
		t.Fatalf("expected provider_reported usage source, got %#v", response.Usage)
	}
	if len(response.Data) != 1 || len(response.Data[0].Embedding) != 3 {
		t.Fatalf("unexpected embedding payload %#v", response.Data)
	}

	if err := requestLogger.Close(context.Background()); err != nil {
		t.Fatalf("requestLogger.Close() error = %v", err)
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/usage?group_by=model&modality=embed", nil)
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
	if usage.TotalRequests != 1 || usage.TotalTokens != 8 {
		t.Fatalf("unexpected usage response %#v", usage)
	}
	if len(usage.ByModel) != 1 || usage.ByModel[0].Model != "openai/text-embedding-3-small" {
		t.Fatalf("unexpected usage by_model %#v", usage.ByModel)
	}
}

func TestEmbeddingsEndpointGoogle(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/gemini-embedding-001:batchEmbedContents" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"embeddings":[{"values":[1.5,2.25]}]
		}`))
	}))
	defer upstream.Close()

	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"google/*"},
	}}
	cfg.Routing.Aliases = map[string]string{}
	cfg.Providers = map[string]config.ProviderConfig{
		"google": {
			APIKey:  "google-key",
			BaseURL: upstream.URL,
			Timeout: time.Second,
			Models: map[string]config.ModelConfig{
				"gemini-embedding-001": {
					Modality:   modality.ModalityEmbed,
					Dimensions: 768,
				},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})
	body := strings.NewReader(`{"model":"google/gemini-embedding-001","input":"hello","encoding_format":"base64"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Model string `json:"model"`
		Data  []struct {
			Embedding string `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode embed response: %v", err)
	}
	if response.Model != "google/gemini-embedding-001" {
		t.Fatalf("expected canonical model, got %q", response.Model)
	}
	if len(response.Data) != 1 || response.Data[0].Embedding == "" {
		t.Fatalf("expected base64 embedding output, got %#v", response.Data)
	}
}

func TestEmbeddingsEndpointGoogleBatch(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/gemini-embedding-001:batchEmbedContents" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		var payload struct {
			Requests []struct {
				Model string `json:"model"`
			} `json:"requests"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode upstream payload: %v", err)
		}
		if len(payload.Requests) != 2 {
			t.Fatalf("expected 2 batch requests, got %d", len(payload.Requests))
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"embeddings":[
				{"values":[1.5,2.25]},
				{"values":[3.5,4.75]}
			]
		}`))
	}))
	defer upstream.Close()

	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"google/*"},
	}}
	cfg.Routing.Aliases = map[string]string{}
	cfg.Providers = map[string]config.ProviderConfig{
		"google": {
			APIKey:  "google-key",
			BaseURL: upstream.URL,
			Timeout: time.Second,
			Models: map[string]config.ModelConfig{
				"gemini-embedding-001": {
					Modality:   modality.ModalityEmbed,
					Dimensions: 768,
				},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})
	body := strings.NewReader(`{"model":"google/gemini-embedding-001","input":["hello","world"],"encoding_format":"base64"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Data []struct {
			Embedding string `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode embed response: %v", err)
	}
	if len(response.Data) != 2 || response.Data[0].Embedding == "" || response.Data[1].Embedding == "" {
		t.Fatalf("expected 2 base64 embedding outputs, got %#v", response.Data)
	}
}

func TestImageGenerationEndpointValidatesCapabilityBeforeAdapter(t *testing.T) {
	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"openai/*"},
	}}
	cfg.Routing.Aliases = map[string]string{}
	cfg.Providers["openai"] = config.ProviderConfig{
		APIKey:  "sk-openai",
		BaseURL: "https://api.openai.com/v1",
		Timeout: time.Minute,
		Models: map[string]config.ModelConfig{
			"gpt-image-2.6-flare": {
				Modality:     modality.ModalityImage,
				Capabilities: []modality.Capability{modality.CapabilityGeneration, modality.CapabilityEditing},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})
	body := strings.NewReader(`{"model":"openai/gpt-image-2.6-flare","prompt":"a lighthouse","reference_images":["https://example.com/ref.png"]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `"type":"capability_not_supported"`) {
		t.Fatalf("expected capability_not_supported error, got %s", res.Body.String())
	}
}

func TestImageGenerationEndpointOpenAI(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"created":1744329600,
			"data":[{"url":"https://example.com/generated.png","revised_prompt":"A lighthouse at dusk"}]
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
	cfg.Routing.Aliases = map[string]string{
		"default-image": "openai/gpt-image-2.6-flare",
	}
	cfg.Providers["openai"] = config.ProviderConfig{
		APIKey:  "sk-openai",
		BaseURL: upstream.URL + "/v1",
		Timeout: time.Second,
		Models: map[string]config.ModelConfig{
			"gpt-image-2.6-flare": {
				Modality:     modality.ModalityImage,
				Capabilities: []modality.Capability{modality.CapabilityGeneration, modality.CapabilityEditing},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})
	body := strings.NewReader(`{"model":"default-image","prompt":"a lighthouse"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Created int64 `json:"created"`
		Data    []struct {
			URL           string `json:"url"`
			RevisedPrompt string `json:"revised_prompt"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode image response: %v", err)
	}
	if response.Created != 1744329600 || len(response.Data) != 1 || response.Data[0].URL != "https://example.com/generated.png" {
		t.Fatalf("unexpected image response %#v", response)
	}
}

func TestImageGenerationEndpointOpenAIInlineImageOutput(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode upstream payload: %v", err)
		}
		if _, ok := payload["response_format"]; ok {
			t.Fatalf("expected gpt-image request to omit response_format, got %#v", payload["response_format"])
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"created":1744329600,
			"data":[{"b64_json":"AQID","revised_prompt":"A lighthouse at dusk"}]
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
	cfg.Routing.Aliases = map[string]string{
		"default-image": "openai/gpt-image-2.6-flare",
	}
	cfg.Providers["openai"] = config.ProviderConfig{
		APIKey:  "sk-openai",
		BaseURL: upstream.URL + "/v1",
		Timeout: time.Second,
		Models: map[string]config.ModelConfig{
			"gpt-image-2.6-flare": {
				Modality:     modality.ModalityImage,
				Capabilities: []modality.Capability{modality.CapabilityGeneration, modality.CapabilityEditing},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})
	body := strings.NewReader(`{"model":"default-image","prompt":"a lighthouse"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Created int64 `json:"created"`
		Data    []struct {
			URL           string `json:"url"`
			RevisedPrompt string `json:"revised_prompt"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode image response: %v", err)
	}
	if response.Created != 1744329600 || len(response.Data) != 1 || response.Data[0].URL != "data:image/png;base64,AQID" {
		t.Fatalf("unexpected image response %#v", response)
	}
}

func TestImageEditEndpointGoogle(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/gemini-3-pro-image:generateContent" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"candidates":[{
				"index":0,
				"content":{"parts":[
					{"inlineData":{"mimeType":"image/png","data":"AQID"}}
				]}
			}]
		}`))
	}))
	defer upstream.Close()

	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"google/*"},
	}}
	cfg.Routing.Aliases = map[string]string{}
	cfg.Providers = map[string]config.ProviderConfig{
		"google": {
			APIKey:  "google-key",
			BaseURL: upstream.URL,
			Timeout: time.Second,
			Models: map[string]config.ModelConfig{
				"gemini-3-pro-image": {
					Modality:     modality.ModalityImage,
					Capabilities: []modality.Capability{modality.CapabilityGeneration, modality.CapabilityEditing, modality.CapabilityMultiReference},
				},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("model", "google/gemini-3-pro-image"); err != nil {
		t.Fatalf("WriteField(model) error = %v", err)
	}
	if err := writer.WriteField("prompt", "Make it brighter"); err != nil {
		t.Fatalf("WriteField(prompt) error = %v", err)
	}
	imageHeader := textproto.MIMEHeader{}
	imageHeader.Set("Content-Disposition", `form-data; name="image"; filename="input.png"`)
	imageHeader.Set("Content-Type", "image/png")
	fileWriter, err := writer.CreatePart(imageHeader)
	if err != nil {
		t.Fatalf("CreatePart() error = %v", err)
	}
	if _, err := fileWriter.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d}); err != nil {
		t.Fatalf("fileWriter.Write() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer.Close() error = %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode image response: %v", err)
	}
	if len(response.Data) != 1 || !strings.HasPrefix(response.Data[0].URL, "data:image/png;base64,") {
		t.Fatalf("unexpected image response %#v", response)
	}
}

func TestImageGenerationEndpointByteDanceAlias(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/images/generations" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if payload["model"] != "doubao-seedream-4.5" {
			t.Fatalf("unexpected model %#v", payload["model"])
		}
		images, ok := payload["image"].([]any)
		if !ok || len(images) != 2 {
			t.Fatalf("expected 2 reference images, got %#v", payload["image"])
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"created":1744329600,
			"data":[{"b64_json":"AQID"}]
		}`))
	}))
	defer upstream.Close()

	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"bytedance/*"},
	}}
	cfg.Providers = map[string]config.ProviderConfig{
		"bytedance": {
			APIKey:  "ark-key",
			BaseURL: upstream.URL + "/api/v3",
			Timeout: time.Second,
			Models: map[string]config.ModelConfig{
				"seedream-4.5": {
					Modality:      modality.ModalityImage,
					Capabilities:  []modality.Capability{modality.CapabilityGeneration, modality.CapabilityEditing, modality.CapabilityMultiReference},
					OutputFormats: []string{"png", "jpeg"},
					Endpoint:      upstream.URL + "/api/v3",
				},
			},
		},
	}
	cfg.Routing.Aliases = map[string]string{
		"default-image": "bytedance/seedream-4.5",
	}

	engine := newGateway(t, Dependencies{Config: cfg})
	body := strings.NewReader(`{"model":"default-image","prompt":"a poster","response_format":"b64_json","reference_images":["https://example.com/ref.png","ZmFrZS1iNjQ="]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Created int64 `json:"created"`
		Data    []struct {
			B64JSON string `json:"b64_json"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode image response: %v", err)
	}
	if response.Created != 1744329600 || len(response.Data) != 1 || response.Data[0].B64JSON != "AQID" {
		t.Fatalf("unexpected image response %#v", response)
	}
}

func TestImageEditEndpointQwen(t *testing.T) {
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode request: %v", err)
			}
			messages := payload["input"].(map[string]any)["messages"].([]any)
			content := messages[0].(map[string]any)["content"].([]any)
			if len(content) != 2 {
				t.Fatalf("expected image + prompt content, got %#v", content)
			}

			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"output":{
					"choices":[{
						"message":{
							"content":[
								{"image":"` + upstream.URL + `/result.png"}
							]
						}
					}]
				}
			}`))
		case "/result.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte{0x89, 'P', 'N', 'G'})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer upstream.Close()

	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"qwen/*"},
	}}
	cfg.Routing.Aliases = map[string]string{}
	cfg.Providers = map[string]config.ProviderConfig{
		"qwen": {
			APIKey:  "qwen-key",
			BaseURL: upstream.URL + "/compatible-mode/v1",
			Timeout: time.Second,
			Models: map[string]config.ModelConfig{
				"qwen-image-2.0": {
					Modality:      modality.ModalityImage,
					Capabilities:  []modality.Capability{modality.CapabilityGeneration, modality.CapabilityEditing},
					OutputFormats: []string{"png"},
				},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("model", "qwen/qwen-image-2.0"); err != nil {
		t.Fatalf("WriteField(model) error = %v", err)
	}
	if err := writer.WriteField("prompt", "Replace the background"); err != nil {
		t.Fatalf("WriteField(prompt) error = %v", err)
	}
	if err := writer.WriteField("response_format", "url"); err != nil {
		t.Fatalf("WriteField(response_format) error = %v", err)
	}
	imageHeader := textproto.MIMEHeader{}
	imageHeader.Set("Content-Disposition", `form-data; name="image"; filename="input.png"`)
	imageHeader.Set("Content-Type", "image/png")
	fileWriter, err := writer.CreatePart(imageHeader)
	if err != nil {
		t.Fatalf("CreatePart() error = %v", err)
	}
	if _, err := fileWriter.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}); err != nil {
		t.Fatalf("fileWriter.Write() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer.Close() error = %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode image response: %v", err)
	}
	if len(response.Data) != 1 || response.Data[0].URL != upstream.URL+"/result.png" {
		t.Fatalf("unexpected image response %#v", response)
	}
}

func TestAudioSpeechEndpointRejectsUnknownVoiceBeforeAdapter(t *testing.T) {
	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"openai/*"},
	}}
	cfg.Routing.Aliases = map[string]string{}
	cfg.Providers["openai"] = config.ProviderConfig{
		APIKey:  "sk-openai",
		BaseURL: "https://api.openai.com/v1",
		Timeout: time.Minute,
		Models: map[string]config.ModelConfig{
			"speech-model": {
				Modality:     modality.ModalityVoice,
				Capabilities: []modality.Capability{modality.CapabilityTTS},
				Voices:       []string{"nova"},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})
	body := strings.NewReader(`{"model":"openai/speech-model","input":"Hello","voice":"echo"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `"code":"unknown_voice"`) {
		t.Fatalf("expected unknown_voice error, got %s", res.Body.String())
	}
}

func TestAudioTranscriptionsEndpointRejectsUnsupportedFormatBeforeAdapter(t *testing.T) {
	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"openai/*"},
	}}
	cfg.Routing.Aliases = map[string]string{}
	cfg.Providers["openai"] = config.ProviderConfig{
		APIKey:  "sk-openai",
		BaseURL: "https://api.openai.com/v1",
		Timeout: time.Minute,
		Models: map[string]config.ModelConfig{
			"whisper-1": {
				Modality:     modality.ModalityVoice,
				Capabilities: []modality.Capability{modality.CapabilitySTT},
				Formats:      []string{"wav"},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("model", "openai/whisper-1"); err != nil {
		t.Fatalf("WriteField(model) error = %v", err)
	}
	fileWriter, err := writer.CreateFormFile("file", "sample.mp3")
	if err != nil {
		t.Fatalf("CreateFormFile() error = %v", err)
	}
	if _, err := fileWriter.Write([]byte("not-real-audio")); err != nil {
		t.Fatalf("fileWriter.Write() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer.Close() error = %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", &body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), `"code":"unsupported_audio_format"`) {
		t.Fatalf("expected unsupported_audio_format error, got %s", res.Body.String())
	}
}

func TestAudioSpeechEndpointOpenAI(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/speech" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		var payload struct {
			Model          string `json:"model"`
			Voice          string `json:"voice"`
			ResponseFormat string `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode upstream payload: %v", err)
		}
		if payload.Model != "speech-model" {
			t.Fatalf("expected provider model speech-model, got %q", payload.Model)
		}
		if payload.Voice != "nova" || payload.ResponseFormat != "wav" {
			t.Fatalf("unexpected payload %#v", payload)
		}

		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write([]byte("RIFFpolaris"))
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
	cfg.Routing.Aliases = map[string]string{
		"default-speech": "openai/speech-model",
	}
	cfg.Providers["openai"] = config.ProviderConfig{
		APIKey:  "sk-openai",
		BaseURL: upstream.URL + "/v1",
		Timeout: time.Second,
		Models: map[string]config.ModelConfig{
			"speech-model": {
				Modality:     modality.ModalityVoice,
				Capabilities: []modality.Capability{modality.CapabilityTTS},
				Voices:       []string{"nova"},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})
	body := strings.NewReader(`{"model":"default-speech","input":"Hello","voice":"nova","response_format":"wav"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}
	if got := res.Header().Get("Content-Type"); got != "audio/wav" {
		t.Fatalf("unexpected Content-Type %q", got)
	}
	if got := res.Body.String(); got != "RIFFpolaris" {
		t.Fatalf("unexpected body %q", got)
	}
}

func TestAudioSpeechEndpointByteDance(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/tts/unidirectional/sse" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("X-Api-Key"); got != "speech-key" {
			t.Fatalf("unexpected X-Api-Key header %q", got)
		}
		if got := r.Header.Get("X-Api-Resource-Id"); got != "seed-tts-2.0" {
			t.Fatalf("unexpected X-Api-Resource-Id header %q", got)
		}

		var payload struct {
			User struct {
				UID string `json:"uid"`
			} `json:"user"`
			ReqParams struct {
				Text    string `json:"text"`
				Speaker string `json:"speaker"`
				Audio   struct {
					Format     string `json:"format"`
					SampleRate int    `json:"sample_rate"`
				} `json:"audio_params"`
			} `json:"req_params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode upstream payload: %v", err)
		}
		if strings.TrimSpace(payload.User.UID) == "" {
			t.Fatalf("expected non-empty uid")
		}
		if payload.ReqParams.Text != "Hello" || payload.ReqParams.Speaker != "zh_female_vv_uranus_bigtts" {
			t.Fatalf("unexpected req_params %#v", payload.ReqParams)
		}
		if payload.ReqParams.Audio.Format != "ogg_opus" || payload.ReqParams.Audio.SampleRate != 24000 {
			t.Fatalf("unexpected audio params %#v", payload.ReqParams.Audio)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: 352\n"))
		_, _ = w.Write([]byte("data: {\"code\":0,\"message\":\"\",\"data\":\"AQID\"}\n\n"))
		_, _ = w.Write([]byte("event: 152\n"))
		_, _ = w.Write([]byte("data: {\"code\":20000000,\"message\":\"OK\"}\n\n"))
	}))
	defer upstream.Close()

	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"bytedance/*"},
	}}
	cfg.Routing.Aliases = map[string]string{
		"default-speech": "bytedance/doubao-tts-2.0",
	}
	cfg.Providers = map[string]config.ProviderConfig{
		"bytedance": {
			SpeechAPIKey: "speech-key",
			Timeout:      time.Second,
			Models: map[string]config.ModelConfig{
				"doubao-tts-2.0": {
					Modality:     modality.ModalityVoice,
					Capabilities: []modality.Capability{modality.CapabilityTTS},
					Voices:       []string{"zh_female_vv_uranus_bigtts"},
					Endpoint:     upstream.URL + "/api/v3/tts/unidirectional/sse",
				},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})
	body := strings.NewReader(`{"model":"default-speech","input":"Hello","voice":"zh_female_vv_uranus_bigtts","response_format":"opus"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}
	if got := res.Header().Get("Content-Type"); got != "audio/ogg" {
		t.Fatalf("unexpected Content-Type %q", got)
	}
	if got := res.Body.Bytes(); len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("unexpected body %#v", got)
	}
}

func TestAudioTranscriptionsEndpointOpenAI(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("ParseMultipartForm() error = %v", err)
		}
		if got := r.FormValue("model"); got != "whisper-1" {
			t.Fatalf("unexpected model %q", got)
		}
		if got := r.FormValue("response_format"); got != "verbose_json" {
			t.Fatalf("unexpected response_format %q", got)
		}
		if got := r.Form["timestamp_granularities[]"]; len(got) != 1 || got[0] != "segment" {
			t.Fatalf("unexpected timestamp_granularities %#v", got)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"text":"Hello, this is a transcription.",
			"language":"en",
			"duration":3.42,
			"segments":[{"id":0,"start":0.0,"end":3.42,"text":"Hello, this is a transcription."}]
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
	cfg.Routing.Aliases = map[string]string{}
	cfg.Providers["openai"] = config.ProviderConfig{
		APIKey:  "sk-openai",
		BaseURL: upstream.URL + "/v1",
		Timeout: time.Second,
		Models: map[string]config.ModelConfig{
			"whisper-1": {
				Modality:     modality.ModalityVoice,
				Capabilities: []modality.Capability{modality.CapabilitySTT},
				Formats:      []string{"wav"},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("model", "openai/whisper-1"); err != nil {
		t.Fatalf("WriteField(model) error = %v", err)
	}
	if err := writer.WriteField("response_format", "json"); err != nil {
		t.Fatalf("WriteField(response_format) error = %v", err)
	}
	fileWriter, err := writer.CreateFormFile("file", "sample.wav")
	if err != nil {
		t.Fatalf("CreateFormFile() error = %v", err)
	}
	if _, err := fileWriter.Write([]byte("wav-bytes")); err != nil {
		t.Fatalf("fileWriter.Write() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer.Close() error = %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", &body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}

	var response struct {
		Text     string `json:"text"`
		Language string `json:"language"`
		Segments []struct {
			Text string `json:"text"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.Text != "Hello, this is a transcription." || response.Language != "en" {
		t.Fatalf("unexpected response %#v", response)
	}
	if len(response.Segments) != 1 || response.Segments[0].Text != "Hello, this is a transcription." {
		t.Fatalf("unexpected segments %#v", response.Segments)
	}
}

func TestAudioTranscriptionsEndpointByteDance(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/auc/bigmodel/recognize/flash" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("X-Api-Key"); got != "speech-key" {
			t.Fatalf("unexpected X-Api-Key header %q", got)
		}
		if got := r.Header.Get("X-Api-Resource-Id"); got != "volc.bigasr.auc_turbo" {
			t.Fatalf("unexpected X-Api-Resource-Id header %q", got)
		}
		if got := r.Header.Get("X-Api-Sequence"); got != "-1" {
			t.Fatalf("unexpected X-Api-Sequence header %q", got)
		}

		var payload struct {
			Request struct {
				ModelName string `json:"model_name"`
			} `json:"request"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode upstream payload: %v", err)
		}
		if payload.Request.ModelName != "bigmodel" {
			t.Fatalf("unexpected model_name %q", payload.Request.ModelName)
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Api-Status-Code", "20000000")
		_, _ = w.Write([]byte(`{
			"audio_info":{"duration":3000},
			"result":{
				"text":"Hello ByteDance",
				"utterances":[
					{"start_time":0,"end_time":1500,"text":"Hello"},
					{"start_time":1500,"end_time":3000,"text":"ByteDance"}
				]
			}
		}`))
	}))
	defer upstream.Close()

	cfg := testConfig(t)
	cfg.Auth.Mode = config.AuthModeStatic
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{
		Name:          "test-key",
		KeyHash:       middleware.HashAPIKey("secret"),
		RateLimit:     "10/min",
		AllowedModels: []string{"bytedance/*"},
	}}
	cfg.Routing.Aliases = map[string]string{
		"default-transcription": "bytedance/doubao-asr-2.0",
	}
	cfg.Providers = map[string]config.ProviderConfig{
		"bytedance": {
			SpeechAPIKey: "speech-key",
			Timeout:      time.Second,
			Models: map[string]config.ModelConfig{
				"doubao-asr-2.0": {
					Modality:     modality.ModalityVoice,
					Capabilities: []modality.Capability{modality.CapabilitySTT},
					Formats:      []string{"wav", "mp3"},
					Endpoint:     upstream.URL + "/api/v3/auc/bigmodel/recognize/flash",
				},
			},
		},
	}

	engine := newGateway(t, Dependencies{Config: cfg})

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("model", "default-transcription"); err != nil {
		t.Fatalf("WriteField(model) error = %v", err)
	}
	if err := writer.WriteField("response_format", "vtt"); err != nil {
		t.Fatalf("WriteField(response_format) error = %v", err)
	}
	fileWriter, err := writer.CreateFormFile("file", "sample.wav")
	if err != nil {
		t.Fatalf("CreateFormFile() error = %v", err)
	}
	if _, err := fileWriter.Write([]byte("wav-bytes")); err != nil {
		t.Fatalf("fileWriter.Write() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer.Close() error = %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", &body)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", res.Code, res.Body.String())
	}
	if got := res.Header().Get("Content-Type"); got != "text/vtt; charset=utf-8" {
		t.Fatalf("unexpected Content-Type %q", got)
	}
	expectedBody := "WEBVTT\n\n00:00:00.000 --> 00:00:01.500\nHello\n\n00:00:01.500 --> 00:00:03.000\nByteDance\n\n"
	if got := res.Body.String(); got != expectedBody {
		t.Fatalf("unexpected body %q", got)
	}
}
