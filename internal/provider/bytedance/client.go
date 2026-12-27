// Package bytedance is the adapter for ByteDance Volcengine.
package bytedance

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const defaultBaseURL = "https://ark.cn-beijing.volces.com/api/v3"

type Client struct {
	core         *transport.Client
	baseURL      string
	apiKey       string
	appID        string
	speechAPIKey string
	speechToken  string
	projectName  string
	httpClient   *http.Client
}

func NewClient(cfg config.ProviderConfig) *Client {
	baseURL := strings.TrimRight(core.FirstNonEmpty(cfg.BaseURL, defaultBaseURL), "/")
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	client := transport.New(transport.Options{
		BaseURL:         baseURL,
		ProviderName:    "ByteDance",
		ProviderSlug:    "bytedance",
		Auth:            transport.BearerAuth(cfg.APIKey),
		Timeout:         timeout,
		Retry:           transport.RetryPolicy{MaxAttempts: cfg.Retry.MaxAttempts, InitialDelay: cfg.Retry.InitialDelay},
		ErrorTranslator: translateError,
	})
	return &Client{
		core:         client,
		baseURL:      baseURL,
		apiKey:       cfg.APIKey,
		appID:        cfg.AppID,
		speechAPIKey: cfg.SpeechAPIKey,
		speechToken:  cfg.SpeechAccessToken,
		projectName:  core.FirstNonEmpty(strings.TrimSpace(cfg.ProjectName), "default"),
		httpClient:   client.HTTPClient(),
	}
}

// JSONValidate posts to path below endpoint, or below the client's own base URL
// when endpoint is empty: data-plane services live on different hosts.
func (c *Client) JSONValidate(ctx context.Context, endpoint string, path string, body any, out any, validate func() error, mods ...transport.ReqOption) error {
	return c.core.JSONValidate(ctx, http.MethodPost, joinURL(c.resolveBaseURL(endpoint), path), body, out, validate, mods...)
}

func (c *Client) Stream(ctx context.Context, endpoint string, path string, body any, mods ...transport.ReqOption) (*http.Response, error) {
	return c.core.Stream(ctx, http.MethodPost, joinURL(c.resolveBaseURL(endpoint), path), body, append([]transport.ReqOption{transport.WithAccept("text/event-stream")}, mods...)...)
}

func (c *Client) resolveBaseURL(endpoint string) string {
	if trimmed := strings.TrimSpace(endpoint); trimmed != "" {
		return strings.TrimRight(trimmed, "/")
	}
	return c.baseURL
}

func joinURL(baseURL string, path string) string {
	return strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(path, "/")
}

func translateError(providerName string, status int, _ http.Header, body []byte) *apierror.APIError {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
			Param   string `json:"param"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	return apierror.ProviderAPIError(providerName, status, apierror.ProviderErrorDetails{
		Message: parsed.Error.Message,
		Body:    string(body),
		Code:    parsed.Error.Code,
		Param:   parsed.Error.Param,
		Type:    parsed.Error.Type,
	})
}

func translateTransportError(err error, providerName string) error {
	return apierror.ProviderTransportError(err, providerName)
}
