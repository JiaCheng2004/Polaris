// Package googlevertex generates video with the Veo models on Vertex AI.
package googlevertex

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/googlerpc"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	providerName = "Google Vertex"
	providerSlug = "google-vertex"
)

// Client calls the models that Google publishes to one project and location.
type Client struct {
	*transport.Client
	credentials *credentials
	models      string // the path that their names complete
}

// NewClient reads the credentials file, or relies on Application Default
// Credentials when the configuration names none.
func NewClient(cfg config.ProviderConfig) (*Client, error) {
	credentials, err := loadCredentials(strings.TrimSpace(cfg.CredentialsFile))
	if err != nil {
		return nil, err
	}
	return newClient(cfg, credentials), nil
}

func newClient(cfg config.ProviderConfig, credentials *credentials) *Client {
	location := strings.TrimSpace(cfg.Location)
	host := "aiplatform.googleapis.com"
	if location != "global" {
		host = location + "-" + host
	}
	return &Client{
		credentials: credentials,
		models:      fmt.Sprintf("/v1/projects/%s/locations/%s/publishers/google/models/", strings.TrimSpace(cfg.ProjectID), location),
		Client: transport.New(transport.Options{
			BaseURL:      cmp.Or(strings.TrimSpace(cfg.BaseURL), "https://"+host),
			ProviderName: providerName,
			ProviderSlug: providerSlug,
			Auth: func(req *http.Request, _ []byte) error {
				return credentials.authorize(req)
			},
			Timeout:         cfg.Timeout,
			Retry:           transport.RetryPolicy{MaxAttempts: cfg.Retry.MaxAttempts, InitialDelay: cfg.Retry.InitialDelay},
			ErrorTranslator: googlerpc.TranslateError,
		}),
	}
}

// CredentialFingerprint identifies the content of the credentials file. Ambient
// credentials have none, because they can change while the gateway runs.
func (c *Client) CredentialFingerprint() ([sha256.Size]byte, bool) {
	return c.credentials.fingerprint, c.credentials.fingerprint != [sha256.Size]byte{}
}

func (c *Client) call(ctx context.Context, method, model, fallbackModel string, payload any, mods ...transport.ReqOption) (*http.Response, error) {
	return c.Send(ctx, http.MethodPost, c.models+core.ProviderModelName(model, fallbackModel)+":"+method, payload, mods...)
}
