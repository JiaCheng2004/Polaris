package bytedance

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// doAuthenticatedMediaRequest prevents net/http from automatically forwarding
// provider credentials to a Location selected by an upstream media endpoint.
func doAuthenticatedMediaRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	redirectSafeClient := *client
	redirectSafeClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return transport.DoLongBody(&redirectSafeClient, req)
}

func rejectBytedanceMediaRedirect(resp *http.Response) error {
	if resp == nil || resp.StatusCode < http.StatusMultipleChoices || resp.StatusCode >= http.StatusBadRequest {
		return nil
	}
	responseErr := apierror.InvalidResponse("ByteDance returned an unexpected redirect from an authenticated media endpoint.")
	transport.MarkProviderResponseFailure(resp.Body, responseErr)
	return responseErr
}

// bytedanceAssetClient permits the exact operator-configured provider origin
// (needed for loopback evaluation deployments) and routes every other
// provider-authored URL through the public-network-only SSRF client. Trust does
// not extend to redirects and no provider credential is attached to either
// path.
type bytedanceAssetClient struct {
	safe           *transport.SSRFClient
	trustedOrigins map[string]struct{}
	trustedClient  *http.Client
}

func newBytedanceAssetClient(client *Client, endpoint string) *bytedanceAssetClient {
	timeout := 2 * time.Minute
	baseClient := &http.Client{Timeout: timeout}
	if client != nil && client.httpClient != nil {
		baseClient = client.httpClient
		if client.httpClient.Timeout > 0 {
			timeout = client.httpClient.Timeout
		}
	}
	trustedClient := *baseClient
	trustedClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	result := &bytedanceAssetClient{
		safe:           transport.NewSSRFClient(config.FileSSRFConfig{AllowedSchemes: []string{"https"}}, timeout, nil),
		trustedOrigins: make(map[string]struct{}, 2),
		trustedClient:  &trustedClient,
	}
	if client != nil {
		result.addTrustedOrigin(client.resolveBaseURL(endpoint))
		result.addTrustedOrigin(client.baseURL)
	}
	return result
}

func (c *bytedanceAssetClient) addTrustedOrigin(rawURL string) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return
	}
	if origin := mediaOrigin(parsed); origin != "" {
		c.trustedOrigins[origin] = struct{}{}
	}
}

func (c *bytedanceAssetClient) ValidateURL(rawURL string) error {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed == nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return fmt.Errorf("%w: invalid asset URL", transport.ErrUnsafeURL)
	}
	if _, trusted := c.trustedOrigins[mediaOrigin(parsed)]; trusted {
		return nil
	}
	return c.safe.ValidateURL(rawURL)
}

func (c *bytedanceAssetClient) Get(ctx context.Context, rawURL string) (*http.Response, error) {
	if err := c.ValidateURL(rawURL); err != nil {
		return nil, err
	}
	parsed, _ := url.Parse(strings.TrimSpace(rawURL))
	if _, trusted := c.trustedOrigins[mediaOrigin(parsed)]; !trusted {
		return c.safe.Get(ctx, rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := transport.DoLongBody(c.trustedClient, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode < http.StatusBadRequest {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: redirect from trusted provider asset origin", transport.ErrUnsafeURL)
	}
	return resp, nil
}

func mediaOrigin(parsed *url.URL) string {
	if parsed == nil || parsed.User != nil {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(parsed.Host), "."))
	if host == "" {
		return ""
	}
	return scheme + "://" + host
}
