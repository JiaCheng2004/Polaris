package gateway

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path/filepath"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/JiaCheng2004/Polaris/internal/store/sqlite"
	"github.com/gin-gonic/gin"
)

// newGateway returns the complete gateway and holds whatever it answers against the contract.
func newGateway(t testing.TB, deps Dependencies) http.Handler {
	t.Helper()
	return contracttest.Handler(t, bareGateway(t, deps))
}

// bareGateway makes what deps does not name: the models of the configuration, an empty
// database, and a cache.
func bareGateway(t testing.TB, deps Dependencies) *gin.Engine {
	t.Helper()
	if deps.Registry == nil && deps.Runtime == nil {
		registry, warnings, err := provider.New(deps.Config)
		if err != nil || len(warnings) > 0 {
			t.Fatalf("provider.New() = %v, %v", warnings, err)
		}
		deps.Registry = registry
	}
	if deps.Persistence == (Persistence{}) {
		deps.Persistence = NewEvaluationPersistence(testSQLiteStore(t))
	}
	if deps.Cache == nil {
		deps.Cache = cache.NewMemory()
	}
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.DiscardHandler)
	}
	engine, err := NewEngine(deps)
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}
	return engine
}

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{
		Server: config.ServerConfig{
			Host:            "0.0.0.0", // requests of httptest name the host example.com
			Port:            8080,
			ReadTimeout:     30 * time.Second,
			WriteTimeout:    30 * time.Second,
			ShutdownTimeout: 5 * time.Second,
			MaxBodyBytes:    config.DefaultMaxBodyBytes,
			MaxHeaderBytes:  1 << 20,
		},
		Auth: config.AuthConfig{
			Mode: config.AuthModeNone,
		},
		Security: config.SecurityConfig{TokenSigning: config.KeySetConfig{
			ActiveKeyID: "test-primary",
			Keys:        map[string]string{"test-primary": "0123456789abcdef0123456789abcdef"},
		}},
		Cache: config.CacheConfig{
			Driver: "memory",
			RateLimit: config.RateLimitConfig{
				Enabled: true,
				Default: "10/min",
			},
		},
		Reliability: config.Default().Reliability,
		Providers: map[string]config.ProviderConfig{
			"openai": {
				APIKey:  "sk-openai",
				BaseURL: "https://api.openai.com/v1",
				Timeout: time.Minute,
				Models: map[string]config.ModelConfig{
					"gpt-6.2-sol": {
						Modality:     modality.ModalityChat,
						Capabilities: []modality.Capability{modality.CapabilityStreaming, modality.CapabilityJSONMode},
					},
				},
			},
		},
		Routing: config.RoutingConfig{
			Aliases: map[string]string{
				"default-chat": "openai/gpt-6.2-sol",
			},
		},
		Observability: config.ObservabilityConfig{
			Metrics: config.MetricsConfig{
				Enabled: true,
				Path:    "/metrics",
			},
			Logging: config.LoggingConfig{
				Level:  "error",
				Format: "json",
			},
		},
	}
}

func testConfigWithOpenAIBaseURL(t *testing.T, baseURL string) *config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.Providers["openai"] = config.ProviderConfig{
		APIKey:  "sk-openai",
		BaseURL: baseURL,
		Timeout: time.Second,
		Models: map[string]config.ModelConfig{
			"gpt-6.2-sol": {
				Modality: modality.ModalityChat,
				Capabilities: []modality.Capability{
					modality.CapabilityStreaming,
					modality.CapabilityFunctionCalling,
					modality.CapabilityVision,
					modality.CapabilityJSONMode,
				},
				MaxOutputTokens: 16384,
			},
		},
	}
	cfg.Routing.Aliases = map[string]string{
		"default-chat": "openai/gpt-6.2-sol",
	}
	return cfg
}

func testConfigWithProviderBaseURLs(t *testing.T, baseURLs map[string]string) *config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.Providers = map[string]config.ProviderConfig{}

	if baseURL := baseURLs["openai"]; baseURL != "" {
		cfg.Providers["openai"] = config.ProviderConfig{
			APIKey:  "sk-openai",
			BaseURL: baseURL,
			Timeout: time.Second,
			Models: map[string]config.ModelConfig{
				"gpt-6.2-sol": {
					Modality: modality.ModalityChat,
					Capabilities: []modality.Capability{
						modality.CapabilityStreaming,
						modality.CapabilityFunctionCalling,
						modality.CapabilityVision,
						modality.CapabilityJSONMode,
					},
					MaxOutputTokens: 16384,
				},
			},
		}
	}

	if baseURL := baseURLs["deepseek"]; baseURL != "" {
		cfg.Providers["deepseek"] = config.ProviderConfig{
			APIKey:  "sk-deepseek",
			BaseURL: baseURL,
			Timeout: time.Second,
			Models: map[string]config.ModelConfig{
				"deepseek-chat": {
					Modality: modality.ModalityChat,
					Capabilities: []modality.Capability{
						modality.CapabilityStreaming,
						modality.CapabilityFunctionCalling,
					},
				},
			},
		}
	}

	if baseURL := baseURLs["xai"]; baseURL != "" {
		cfg.Providers["xai"] = config.ProviderConfig{
			APIKey:  "sk-xai",
			BaseURL: baseURL,
			Timeout: time.Second,
			Models: map[string]config.ModelConfig{
				"grok-4.7": {
					Modality: modality.ModalityChat,
					Capabilities: []modality.Capability{
						modality.CapabilityStreaming,
						modality.CapabilityFunctionCalling,
					},
				},
			},
		}
	}

	cfg.Routing.Aliases = map[string]string{
		"default-chat": "openai/gpt-6.2-sol",
	}
	return cfg
}

func testSQLiteStore(t testing.TB) *sqlite.Store {
	t.Helper()
	sqliteStore, err := sqlite.New(config.StoreConfig{
		Driver:           "sqlite",
		DSN:              filepath.Join(t.TempDir(), "polaris.db"),
		MaxConnections:   1,
		LogRetentionDays: 30,
		LogBufferSize:    10,
		LogFlushInterval: time.Second,
	})
	if err != nil {
		t.Fatalf("sqlite.New() error = %v", err)
	}
	if err := sqliteStore.Migrate(t.Context()); err != nil {
		t.Fatalf("sqliteStore.Migrate() error = %v", err)
	}
	return sqliteStore
}

func multipartFileBody(t *testing.T, fieldName string, filename string, contentType string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, fieldName, filename))
	header.Set("Content-Type", contentType)
	fileWriter, err := writer.CreatePart(header)
	if err != nil {
		t.Fatalf("CreatePart() error = %v", err)
	}
	if _, err := fileWriter.Write(data); err != nil {
		t.Fatalf("write multipart file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer.Close() error = %v", err)
	}
	return &body, writer.FormDataContentType()
}

func tinyPNGBytes(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatalf("decode tiny png fixture: %v", err)
	}
	return data
}

func minimalZipPackage(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, body := range files {
		part, err := writer.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := part.Write([]byte(body)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func minimalWebPVP8XBytes(width int, height int) []byte {
	payload := []byte{0, 0, 0, 0, byte(width - 1), byte((width - 1) >> 8), byte((width - 1) >> 16), byte(height - 1), byte((height - 1) >> 8), byte((height - 1) >> 16)}
	size := 4 + 8 + len(payload)
	data := []byte{'R', 'I', 'F', 'F', byte(size), byte(size >> 8), byte(size >> 16), byte(size >> 24), 'W', 'E', 'B', 'P', 'V', 'P', '8', 'X', byte(len(payload)), 0, 0, 0}
	data = append(data, payload...)
	return data
}
