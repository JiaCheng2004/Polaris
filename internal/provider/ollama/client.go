// Package ollama adapts Ollama's native chat API.
package ollama

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	providerName   = "Ollama"
	defaultBaseURL = "http://localhost:11434"
	// A local model can take minutes to load before it answers.
	defaultTimeout = 5 * time.Minute
)

// Client is the transport for Ollama's native API.
type Client struct {
	*transport.Client
}

// NewClient returns a client for the server at the configured base URL, which may
// or may not end in /api.
func NewClient(cfg config.ProviderConfig) *Client {
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &Client{transport.New(transport.Options{
		BaseURL:         strings.TrimSuffix(baseURL, "/api") + "/api",
		ProviderName:    providerName,
		ProviderSlug:    "ollama",
		Timeout:         timeout,
		Retry:           transport.RetryPolicy{MaxAttempts: cfg.Retry.MaxAttempts, InitialDelay: cfg.Retry.InitialDelay},
		ErrorTranslator: translateError,
	})}
}

func translateError(providerName string, status int, _ http.Header, body []byte) *apierror.APIError {
	var parsed struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	return apierror.ProviderAPIError(providerName, status, apierror.ProviderErrorDetails{
		Message: parsed.Error,
		Body:    string(body),
	})
}
