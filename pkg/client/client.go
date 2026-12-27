package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultTimeout              = time.Minute
	defaultMaxJSONResponseBytes = int64(8 * 1024 * 1024)
	defaultMaxResponseBytes     = int64(512 * 1024 * 1024)
)

// Client is a Polaris gateway API client. It is safe for concurrent use by
// multiple goroutines. Construct one with [New] and configure it with the
// With* [Option] helpers.
type Client struct {
	baseURL          string
	apiKey           string
	timeout          time.Duration
	httpClient       *http.Client // limited by timeout, including the body
	streamClient     *http.Client // unlimited; open limits the wait for headers
	maxJSONBytes     int64
	maxResponseBytes int64
}

// New constructs a Client for the Polaris gateway at baseURL. The URL must use
// HTTP(S), include a host, and contain no user info, query, or fragment. It may
// have a path, for example when a reverse proxy serves the gateway under a
// prefix. Pass [WithAPIKey], [WithTimeout], or [WithHTTPClient] to configure
// authentication and transport.
func New(baseURL string, opts ...Option) (*Client, error) {
	trimmed := strings.TrimSpace(baseURL)
	if err := validateBaseURL(trimmed); err != nil {
		return nil, err
	}
	client := &Client{
		baseURL:          strings.TrimRight(trimmed, "/"),
		httpClient:       &http.Client{},
		maxJSONBytes:     defaultMaxJSONResponseBytes,
		maxResponseBytes: defaultMaxResponseBytes,
	}
	for _, opt := range opts {
		if err := opt(client); err != nil {
			return nil, err
		}
	}
	client.configureHTTP()
	return client, nil
}

// String names the gateway, so that a logged client does not show its API key.
func (c Client) String() string { return "polaris client of " + c.baseURL }

// GoString is String for the verb %#v.
func (c Client) GoString() string { return c.String() }

func validateBaseURL(baseURL string) error {
	if baseURL == "" {
		return fmt.Errorf("baseURL is required")
	}
	parsed, err := url.Parse(baseURL)
	switch {
	case err != nil:
		return fmt.Errorf("parse baseURL: %w", err)
	case !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https"):
		return fmt.Errorf("baseURL must use http or https")
	case parsed.Host == "":
		return fmt.Errorf("baseURL must include a host")
	case parsed.User != nil:
		return fmt.Errorf("baseURL must not contain user info")
	case parsed.RawQuery != "" || parsed.ForceQuery:
		return fmt.Errorf("baseURL must not contain a query")
	case strings.Contains(baseURL, "#"):
		return fmt.Errorf("baseURL must not contain a fragment")
	default:
		return nil
	}
}

func (c *Client) configureHTTP() {
	if c.timeout <= 0 {
		c.timeout = c.httpClient.Timeout
	}
	if c.timeout <= 0 {
		c.timeout = defaultTimeout
	}
	unary := *c.httpClient
	unary.Timeout = c.timeout
	// A redirect could carry the bearer credential to another host.
	unary.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	stream := unary
	stream.Timeout = 0
	c.httpClient, c.streamClient = &unary, &stream
}

// call describes one HTTP request.
type call struct {
	method         string
	url            string
	accept         string
	contentType    string
	body           io.Reader
	idempotencyKey string
}

// endpoint returns the URL of an API path.
func (c *Client) endpoint(path string, query url.Values) string {
	if len(query) == 0 {
		return c.baseURL + path
	}
	return c.baseURL + path + "?" + query.Encode()
}

// doJSON sends body as JSON and decodes the JSON response into out. Both may be
// nil.
func (c *Client) doJSON(ctx context.Context, method string, path string, query url.Values, body any, out any) error {
	return c.exchangeJSON(ctx, call{method: method, url: c.endpoint(path, query)}, body, out)
}

// createJSON is doJSON for a POST that the gateway executes once per
// idempotency key.
func (c *Client) createJSON(ctx context.Context, path string, key string, body any, out any) error {
	key, err := idempotencyKey(key)
	if err != nil {
		return err
	}
	return c.exchangeJSON(ctx, call{method: http.MethodPost, url: c.endpoint(path, nil), idempotencyKey: key}, body, out)
}

func (c *Client) exchangeJSON(ctx context.Context, request call, body any, out any) error {
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal JSON body: %w", err)
		}
		request.body, request.contentType = bytes.NewReader(payload), "application/json"
	}
	request.accept = "application/json"
	resp, err := c.do(ctx, request)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return c.decodeJSON(resp, out)
}

// do sends a request and returns a successful response. The timeout covers the
// complete exchange, including the response body.
func (c *Client) do(ctx context.Context, request call) (*http.Response, error) {
	return c.send(ctx, c.httpClient, request)
}

// open sends a request whose upload or response may take longer than the
// timeout. The timeout covers only the wait for the response headers, starting
// when the request body is sent. After that, ctx alone limits the exchange.
func (c *Client) open(ctx context.Context, request call) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	expired := fmt.Errorf("timeout: no response headers within %s: %w", c.timeout, context.DeadlineExceeded)
	received, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		if headersTookTooLong(c.timeout, request.body, received) {
			cancel(expired)
		}
	}()
	resp, err := c.send(ctx, c.streamClient, request)
	close(received)
	<-watched

	if err == nil && context.Cause(ctx) == expired {
		_ = resp.Body.Close()
		err = responseError(resp, expired)
	}
	if err != nil {
		cancel(nil)
		return nil, err
	}
	resp.Body = &streamBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

func headersTookTooLong(timeout time.Duration, body io.Reader, received <-chan struct{}) bool {
	if upload, ok := body.(*uploadBody); ok {
		select {
		case <-upload.closed:
		case <-received:
			return false
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-received:
		return false
	}
}

// streamBody ends the request when the caller closes the response body.
type streamBody struct {
	io.ReadCloser
	cancel context.CancelCauseFunc
}

// Close closes the response body first, because a cancelled request loses its
// connection.
func (b *streamBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel(nil)
	return err
}

func (c *Client) send(ctx context.Context, httpClient *http.Client, request call) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, request.method, request.url, request.body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", withoutURL(err))
	}
	if upload, ok := request.body.(*uploadBody); ok {
		req.ContentLength = upload.length
	}
	if c.apiKey != "" && c.sameGatewayOrigin(req.URL) {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	setHeader(req, "Accept", request.accept)
	setHeader(req, "Content-Type", request.contentType)
	setHeader(req, "Idempotency-Key", request.idempotencyKey)

	resp, err := httpClient.Do(req)
	if err != nil {
		if cause := context.Cause(ctx); errors.Is(cause, context.DeadlineExceeded) {
			err = cause
		}
		return nil, requestError(req, err)
	}
	resp.Request = req
	if !isHTTPSuccess(resp.StatusCode) {
		defer func() { _ = resp.Body.Close() }()
		return nil, readAPIError(resp)
	}
	return resp, nil
}

func setHeader(req *http.Request, name string, value string) {
	if value != "" {
		req.Header.Set(name, value)
	}
}

func isHTTPSuccess(statusCode int) bool {
	return statusCode >= http.StatusOK && statusCode < http.StatusMultipleChoices
}

func (c *Client) decodeJSON(resp *http.Response, out any) error {
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	payload, err := c.readJSON(resp)
	if err == nil {
		err = json.Unmarshal(payload, out)
	}
	if err != nil {
		return responseError(resp, fmt.Errorf("decode JSON response: %w", err))
	}
	return nil
}

func (c *Client) readJSON(resp *http.Response) ([]byte, error) {
	contentType := resp.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json") {
		return nil, fmt.Errorf("unexpected JSON response Content-Type %q", contentType)
	}
	return readBody(resp, c.maxJSONBytes)
}

// readBody reads the complete response body unless it is larger than limit.
func readBody(resp *http.Response, limit int64) ([]byte, error) {
	tooLarge := fmt.Errorf("response body exceeds %d bytes", limit)
	if resp.ContentLength > limit {
		return nil, tooLarge
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(payload)) > limit {
		return nil, tooLarge
	}
	return payload, nil
}

// resolveURL returns the absolute form of a URL from the gateway. A relative
// URL is appended to the base URL, which may have a path prefix.
func (c *Client) resolveURL(rawURL string) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	target, err := url.Parse(rawURL)
	if err == nil && !target.IsAbs() {
		target, err = url.Parse(c.baseURL + "/" + strings.TrimLeft(rawURL, "/"))
	}
	if err != nil {
		return nil, fmt.Errorf("parse target URL: %w", withoutURL(err))
	}
	if target.User != nil || target.Hostname() == "" {
		return nil, fmt.Errorf("target URL must include a host and must not contain user info")
	}
	return target, nil
}

func (c *Client) sameGatewayOrigin(target *url.URL) bool {
	base, err := url.Parse(c.baseURL)
	if err != nil || target.User != nil {
		return false
	}
	baseScheme := normalizedGatewayScheme(base.Scheme)
	targetScheme := normalizedGatewayScheme(target.Scheme)
	return baseScheme == targetScheme &&
		strings.EqualFold(base.Hostname(), target.Hostname()) &&
		effectivePort(base, baseScheme) == effectivePort(target, targetScheme)
}

func normalizedGatewayScheme(scheme string) string {
	switch strings.ToLower(scheme) {
	case "http", "ws":
		return "http"
	case "https", "wss":
		return "https"
	default:
		return ""
	}
}

func effectivePort(parsed *url.URL, normalizedScheme string) string {
	if port := parsed.Port(); port != "" {
		return port
	}
	if normalizedScheme == "https" {
		return "443"
	}
	return "80"
}
