package openai

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/audiohelper"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

const (
	realtimeTransport = "openai_realtime"
	realtimeProvider  = "OpenAI"

	maxRealtimeOutputTokens = 32000 // the most that any Realtime model gives in one response
	maxRealtimeOutputLimit  = 4096  // the highest limit that the API takes
)

var realtimeTurnModes = []string{modality.TurnDetectionManual, modality.TurnDetectionServerVAD}

// realtimeAdapter serves an audio model through OpenAI's Realtime API.
type realtimeAdapter struct {
	client        *Client
	model         string // the name that clients use
	providerModel string
	address       string
}

func newRealtimeAdapter(client *Client, model string, session config.AudioRealtimeConfig) modality.AudioAdapter {
	providerModel := core.FirstNonEmpty(strings.TrimSpace(session.Model), core.ProviderModelName("", model))
	address, err := realtimeAddress(session.URL, client.BaseURL(), providerModel)
	if err != nil {
		return nil
	}
	return &realtimeAdapter{client: client, model: model, providerModel: providerModel, address: address}
}

// realtimeAddress returns the WebSocket address of model. Without a configured
// one, the endpoint is part of the HTTP API at baseURL.
func realtimeAddress(configured, baseURL, model string) (string, error) {
	configured = strings.TrimSpace(configured)
	address, err := url.Parse(core.FirstNonEmpty(configured, strings.TrimSpace(baseURL)))
	if err != nil {
		return "", err
	}
	if configured == "" {
		address = address.JoinPath("realtime")
	}
	switch address.Scheme {
	case "http":
		address.Scheme = "ws"
	case "https":
		address.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported scheme %q", address.Scheme)
	}
	if address.Host == "" {
		return "", fmt.Errorf("missing host")
	}
	query := address.Query()
	query.Set("model", model)
	address.RawQuery = query.Encode()
	address.Fragment = ""
	return address.String(), nil
}

// ValidateConfig checks a session configuration without calling OpenAI.
func (a *realtimeAdapter) ValidateConfig(cfg *modality.AudioSessionConfig) error {
	_, err := a.settings(cfg)
	return err
}

// Connect starts a session. It dials OpenAI once the client sends input.
func (a *realtimeAdapter) Connect(ctx context.Context, cfg *modality.AudioSessionConfig) (modality.AudioSession, error) {
	settings, err := a.settings(cfg)
	if err != nil {
		return nil, err
	}
	return newRealtimeSession(ctx, a, settings), nil
}

func (a *realtimeAdapter) settings(cfg *modality.AudioSessionConfig) (modality.AudioSessionConfig, error) {
	settings, err := audiohelper.NewSettings(a.model, cfg, realtimeTurnModes...)
	settings.MaxOutputTokens = realtimeOutputLimit(settings.MaxOutputTokens)
	return settings, err
}

// realtimeOutputLimit returns the limit that keeps a response within ceiling, or
// zero to leave it to the model's own maximum. A ceiling between the two is kept
// by the highest limit that the API takes.
func realtimeOutputLimit(ceiling int) int {
	if ceiling <= 0 || ceiling >= maxRealtimeOutputTokens {
		return 0
	}
	return min(ceiling, maxRealtimeOutputLimit)
}
