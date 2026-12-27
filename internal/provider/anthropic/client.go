// Package anthropic adapts the Anthropic Messages and Files APIs.
package anthropic

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	defaultBaseURL = "https://api.anthropic.com"
	defaultTimeout = 2 * time.Minute
	// The next version, 2026-10-21, rejects temperature, top_p, and top_k on every
	// model. Clients may still send them to the models that accept them.
	apiVersion = "2023-06-01"
)

// Client is the transport for the Anthropic API.
type Client struct {
	*transport.Client
}

func NewClient(cfg config.ProviderConfig) *Client {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &Client{transport.New(transport.Options{
		BaseURL:      core.FirstNonEmpty(cfg.BaseURL, defaultBaseURL),
		ProviderName: "Anthropic",
		ProviderSlug: "anthropic",
		StaticHeaders: map[string]string{
			"x-api-key":         cfg.APIKey,
			"anthropic-version": apiVersion,
		},
		Timeout:         timeout,
		Retry:           transport.RetryPolicy{MaxAttempts: cfg.Retry.MaxAttempts, InitialDelay: cfg.Retry.InitialDelay},
		ErrorTranslator: translateError,
	})}
}

// withBetas requests beta features.
func withBetas(betas ...string) transport.ReqOption {
	if len(betas) == 0 {
		return func(*transport.Request) {}
	}
	return transport.WithHeader("anthropic-beta", strings.Join(betas, ","))
}

type errorEnvelope struct {
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func translateError(providerName string, status int, _ http.Header, body []byte) *apierror.APIError {
	var envelope errorEnvelope
	_ = json.Unmarshal(body, &envelope)
	return apierror.ProviderAPIError(providerName, status, apierror.ProviderErrorDetails{
		Message: envelope.Error.Message,
		Body:    string(body),
		Type:    envelope.Error.Type,
	})
}

// reportedError translates an error event inside a stream.
func reportedError(payload []byte) error {
	var envelope errorEnvelope
	_ = json.Unmarshal(payload, &envelope)
	return apierror.ProviderReportedError("Anthropic", apierror.ProviderErrorDetails{
		Message: envelope.Error.Message,
		Type:    envelope.Error.Type,
	})
}
