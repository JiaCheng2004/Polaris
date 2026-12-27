// Package replicate generates video with the models that Replicate hosts.
package replicate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/remotemedia"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	providerName = "Replicate"
	providerSlug = "replicate"
)

type Client struct {
	*transport.Client
	auth  transport.AuthFunc
	files remotemedia.Client // for output files, which other hosts serve
}

func NewClient(cfg config.ProviderConfig) *Client {
	timeout := cmp.Or(max(cfg.Timeout, 0), 2*time.Minute)
	auth := transport.BearerAuth(strings.TrimSpace(cfg.APIKey))
	return &Client{
		Client: transport.New(transport.Options{
			BaseURL:         cmp.Or(strings.TrimSpace(cfg.BaseURL), "https://api.replicate.com/v1"),
			ProviderName:    providerName,
			ProviderSlug:    providerSlug,
			Auth:            auth,
			Timeout:         timeout,
			Retry:           transport.RetryPolicy{MaxAttempts: cfg.Retry.MaxAttempts, InitialDelay: cfg.Retry.InitialDelay},
			ErrorTranslator: translateError,
		}),
		auth:  auth,
		files: transport.NewSSRFClient(config.FileSSRFConfig{}, timeout, validateFileURL),
	}
}

// openFile requests an output file. Replicate documents that this takes the API
// token, and validateFileURL makes sure that nobody else receives it.
func (c *Client) openFile(ctx context.Context, location string) (*http.Response, error) {
	invalid := apierror.NewError(http.StatusBadGateway, "provider_error", "provider_asset_url_invalid", "", "Replicate returned an invalid address for the output file.")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, invalid
	}
	if err := c.auth(req, nil); err != nil {
		return nil, err
	}
	resp, err := c.files.Do(req)
	switch {
	case transport.IsUnsafeURL(err):
		return nil, invalid
	case err != nil:
		return nil, apierror.ProviderTransportError(err, providerName)
	}
	return resp, nil
}

// validateFileURL accepts the hosts that serve output files. The HTTP client has
// already made sure that the scheme is https.
func validateFileURL(location *url.URL) error {
	host := strings.ToLower(strings.TrimSuffix(location.Hostname(), "."))
	if host != "replicate.delivery" && !strings.HasSuffix(host, ".replicate.delivery") {
		return errors.New("the host does not belong to Replicate")
	}
	if port := location.Port(); port != "" && port != "443" {
		return errors.New("the port is not the one for HTTPS")
	}
	return nil
}

func translateError(provider string, status int, _ http.Header, body []byte) *apierror.APIError {
	var problem struct {
		Detail string `json:"detail"`
		Title  string `json:"title"`
		Error  string `json:"error"`
		Type   string `json:"type"`
	}
	_ = json.Unmarshal(body, &problem)
	return apierror.ProviderAPIError(provider, status, apierror.ProviderErrorDetails{
		Message: core.FirstNonEmpty(problem.Detail, problem.Error, problem.Title),
		Body:    string(body),
		Type:    problem.Type,
	})
}
