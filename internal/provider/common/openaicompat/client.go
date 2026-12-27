// Package openaicompat implements chat and embeddings for the providers that
// speak OpenAI's wire format. A Profile holds what differs between them.
package openaicompat

import (
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// Profile describes one provider that speaks OpenAI's wire format.
type Profile struct {
	Slug    string // label in metrics and spans
	Name    string // display name in error messages
	BaseURL string // address used when the configuration names none

	// Efforts lists the reasoning levels that the models know. It is optional.
	Efforts chattools.Efforts

	// AdjustRequest fits a translated chat request to what the provider accepts.
	// It is optional.
	AdjustRequest func(*ChatRequest)
}

// Client is the connection to one provider with one credential.
type Client struct {
	*transport.Client
	apiKey        string
	efforts       chattools.Efforts
	adjustRequest func(*ChatRequest)
}

func NewClient(profile Profile, cfg config.ProviderConfig) *Client {
	return &Client{
		Client: transport.New(transport.Options{
			BaseURL:         core.FirstNonEmpty(cfg.BaseURL, profile.BaseURL),
			ProviderName:    profile.Name,
			ProviderSlug:    profile.Slug,
			Auth:            transport.BearerAuth(cfg.APIKey),
			Timeout:         cfg.Timeout,
			Retry:           transport.RetryPolicy{MaxAttempts: cfg.Retry.MaxAttempts, InitialDelay: cfg.Retry.InitialDelay},
			ErrorTranslator: translateError,
		}),
		apiKey:        cfg.APIKey,
		efforts:       profile.Efforts,
		adjustRequest: profile.AdjustRequest,
	}
}

// APIKey returns the credential for adapters that open their own connections.
func (c *Client) APIKey() string { return c.apiKey }
