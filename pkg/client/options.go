package client

import (
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

// Option configures a [Client] at construction time. Pass options to [New].
type Option func(*Client) error

// WithAPIKey sets the bearer API key sent on every request.
func WithAPIKey(apiKey string) Option {
	return func(client *Client) error {
		client.apiKey = strings.TrimSpace(apiKey)
		return nil
	}
}

// WithTimeout sets the time limit of a request, one minute by default. It
// covers the complete exchange, including the response body. For streams, file
// uploads, file and video downloads, and WebSocket sessions it covers only the
// wait for the gateway's answer; the context limits the rest.
//
// The timeout must be greater than zero. It replaces the timeout of a client
// passed to [WithHTTPClient].
func WithTimeout(timeout time.Duration) Option {
	return func(client *Client) error {
		if timeout <= 0 {
			return fmt.Errorf("timeout must be greater than zero")
		}
		client.timeout = timeout
		return nil
	}
}

// WithMaxResponseBytes limits buffered binary responses. It protects callers
// from an unexpectedly large file, audio, or video response. The
// default is 512 MiB.
func WithMaxResponseBytes(maxBytes int64) Option {
	return func(client *Client) error {
		if maxBytes <= 0 || maxBytes == math.MaxInt64 {
			return fmt.Errorf("max response bytes must be between 1 and %d", int64(math.MaxInt64-1))
		}
		client.maxResponseBytes = maxBytes
		return nil
	}
}

// WithMaxJSONResponseBytes limits buffered successful JSON responses. The
// default is 8 MiB. Error envelopes keep their smaller independent ceiling.
func WithMaxJSONResponseBytes(maxBytes int64) Option {
	return func(client *Client) error {
		if maxBytes <= 0 || maxBytes == math.MaxInt64 {
			return fmt.Errorf("max JSON response bytes must be between 1 and %d", int64(math.MaxInt64-1))
		}
		client.maxJSONBytes = maxBytes
		return nil
	}
}

// WithHTTPClient sets the HTTP client whose transport, cookie jar, and timeout
// Polaris uses. The client is copied; its transport stays shared. WebSocket
// sessions use the proxy, dial, and TLS settings of an [http.Transport].
//
// Polaris never follows redirects, whatever CheckRedirect says, so that the API
// key cannot reach another host. A custom RoundTripper that follows redirects
// itself is outside this protection.
func WithHTTPClient(httpClient *http.Client) Option {
	return func(client *Client) error {
		if httpClient == nil {
			return fmt.Errorf("httpClient must not be nil")
		}
		clone := *httpClient
		client.httpClient = &clone
		return nil
	}
}
