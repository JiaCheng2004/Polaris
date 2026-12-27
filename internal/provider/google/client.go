// Package google reaches Gemini models through the Gemini API, which takes an
// API key. Vertex AI is a provider of its own.
package google

import (
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/googlerpc"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const providerName = "Google"

// Client is the Gemini API transport.
type Client struct {
	*transport.Client
}

func NewClient(cfg config.ProviderConfig) *Client {
	return &Client{transport.New(transport.Options{
		BaseURL:         core.FirstNonEmpty(cfg.BaseURL, "https://generativelanguage.googleapis.com"),
		ProviderName:    providerName,
		ProviderSlug:    "google",
		Auth:            transport.APIKeyHeaderAuth("x-goog-api-key", cfg.APIKey),
		Timeout:         cfg.Timeout,
		Retry:           transport.RetryPolicy{MaxAttempts: cfg.Retry.MaxAttempts, InitialDelay: cfg.Retry.InitialDelay},
		ErrorTranslator: googlerpc.TranslateError,
	})}
}

func methodPath(model, method string) string {
	return "/v1beta/models/" + model + ":" + method
}
