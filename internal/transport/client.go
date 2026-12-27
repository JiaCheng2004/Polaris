// Package transport sends every outbound HTTP request of the gateway. Client
// serves one provider: it authenticates, retries, limits and decodes, and
// translates errors. SSRFClient fetches URLs that somebody else chose. Whatever
// the way, each round trip is one attempt of the gateway request (see package
// execution) and reports how it ended.
package transport

import (
	"bytes"
	"cmp"
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/obs"
)

// AuthFunc adds the credentials to a request, once for every attempt. It also
// receives the body, because AWS and Volcengine sign it.
type AuthFunc func(req *http.Request, body []byte) error

// ErrorTranslator turns a provider's error response into a canonical error.
type ErrorTranslator func(providerName string, status int, header http.Header, body []byte) *apierror.APIError

// Options configures a Client.
type Options struct {
	BaseURL         string
	ProviderName    string   // for error messages, e.g. "OpenAI"
	ProviderSlug    string   // the provider's name in the configuration, e.g. "openai"
	Auth            AuthFunc // nil sends no credentials
	StaticHeaders   map[string]string
	Timeout         time.Duration
	Retry           RetryPolicy
	ErrorTranslator ErrorTranslator
	// HTTPClient replaces the client that New would build, including Timeout and
	// the tracing of requests. Tests use it.
	HTTPClient *http.Client
}

// Client is a configured outbound HTTP client for one provider.
type Client struct {
	baseURL       string
	providerName  string
	slug          string
	auth          AuthFunc
	staticHeaders map[string]string
	retry         RetryPolicy
	translateErr  ErrorTranslator
	httpClient    *http.Client
}

const maxErrorBodyBytes = 64 << 10

// defaultTransports shares connection pools between hot-reloaded clients with
// the same response-header deadline. Its LRU bound prevents a long-running
// sequence of distinct operator-configured timeouts from retaining transports
// and idle pools forever.
var defaultTransports = newDefaultTransportCache(64)

// DefaultTransport returns the transport for servers that have to begin their answers within
// this time. All that ask for the same time share its connections.
func DefaultTransport(timeout time.Duration) *http.Transport {
	return defaultTransports.get(timeout)
}

type cachedDefaultTransport struct {
	timeout   time.Duration
	transport *http.Transport
}

type defaultTransportCache struct {
	mu       sync.Mutex
	capacity int
	lru      *list.List
	entries  map[time.Duration]*list.Element
}

func newDefaultTransportCache(capacity int) *defaultTransportCache {
	if capacity < 1 {
		capacity = 1
	}
	return &defaultTransportCache{
		capacity: capacity,
		lru:      list.New(),
		entries:  make(map[time.Duration]*list.Element, capacity),
	}
}

func (c *defaultTransportCache) get(timeout time.Duration) *http.Transport {
	c.mu.Lock()
	if existing, ok := c.entries[timeout]; ok {
		c.lru.MoveToFront(existing)
		transport := existing.Value.(*cachedDefaultTransport).transport
		c.mu.Unlock()
		return transport
	}
	created := http.DefaultTransport.(*http.Transport).Clone()
	created.MaxIdleConns = max(created.MaxIdleConns, 256)
	created.MaxIdleConnsPerHost = max(created.MaxIdleConnsPerHost, 64)
	created.ResponseHeaderTimeout = timeout
	element := c.lru.PushFront(&cachedDefaultTransport{timeout: timeout, transport: created})
	c.entries[timeout] = element
	var evicted *http.Transport
	if c.lru.Len() > c.capacity {
		oldest := c.lru.Back()
		entry := oldest.Value.(*cachedDefaultTransport)
		delete(c.entries, entry.timeout)
		c.lru.Remove(oldest)
		evicted = entry.transport
	}
	c.mu.Unlock()
	if evicted != nil {
		evicted.CloseIdleConnections()
	}
	return created
}

// New builds a Client.
func New(opts Options) *Client {
	slug := opts.ProviderSlug
	if slug == "" {
		slug = strings.ToLower(strings.TrimSpace(opts.ProviderName))
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		timeout := opts.Timeout
		if timeout <= 0 {
			timeout = time.Minute
		}
		httpClient = &http.Client{
			Timeout:   timeout,
			Transport: obs.NewProviderTransport(slug, DefaultTransport(timeout)),
		}
	}
	// Following a redirect could carry the credential to another host. Files that
	// a provider only links to are fetched without it, through SSRFClient.
	if httpClient.CheckRedirect == nil {
		clientCopy := *httpClient
		clientCopy.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		httpClient = &clientCopy
	}
	return &Client{
		baseURL:       strings.TrimRight(opts.BaseURL, "/"),
		providerName:  opts.ProviderName,
		slug:          slug,
		auth:          opts.Auth,
		staticHeaders: maps.Clone(opts.StaticHeaders),
		retry:         opts.Retry,
		translateErr:  opts.ErrorTranslator,
		httpClient:    wrapHTTPClient(httpClient, slug),
	}
}

// BaseURL returns the client's configured base URL (no trailing slash).
func (c *Client) BaseURL() string { return c.baseURL }

// ProviderName returns the display name used in error messages.
func (c *Client) ProviderName() string { return c.providerName }

// HTTPClient returns the client for a request that Do cannot make. It neither
// authenticates nor repeats the request.
func (c *Client) HTTPClient() *http.Client { return c.httpClient }

// Request is one logical request, which may take several attempts. A BodyReader
// can be read only once, so it allows only one.
type Request struct {
	Method      string
	Path        string // relative to BaseURL, or an absolute URL
	Query       url.Values
	Body        []byte
	BodyReader  io.Reader
	ContentType string
	Accept      string
	Headers     map[string]string
	// Retryable opts a POST into the provider's retry policy. Set it only for
	// stateless inference: never for jobs, uploads, or tools, where a repeated
	// request repeats a side effect.
	Retryable bool
	// Streaming sends the request with DoLongBody.
	Streaming bool
	// ContentLength is the size of BodyReader when it is known.
	ContentLength int64
	// MaxResponseBytes replaces DefaultMaxJSONResponseBytes for this response.
	MaxResponseBytes int64
	// MissingOK treats 404 and 410 as success, so a deletion can be repeated.
	MissingOK bool
}

// ReqOption adjusts a Request that a method of Client builds.
type ReqOption func(*Request)

// WithAccept sets the Accept header.
func WithAccept(accept string) ReqOption { return func(r *Request) { r.Accept = accept } }

// WithHeader sets one per-request header.
func WithHeader(key, value string) ReqOption {
	return func(r *Request) {
		if r.Headers == nil {
			r.Headers = map[string]string{}
		}
		r.Headers[key] = value
	}
}

// WithHeaders sets several per-request headers.
func WithHeaders(headers map[string]string) ReqOption {
	return func(r *Request) {
		if len(headers) == 0 {
			return
		}
		if r.Headers == nil {
			r.Headers = map[string]string{}
		}
		maps.Copy(r.Headers, headers)
	}
}

// WithQuery sets the query string.
func WithQuery(q url.Values) ReqOption { return func(r *Request) { r.Query = q } }

// WithRetryable opts a POST into the provider's retry policy; see
// Request.Retryable. Idempotent methods are retried without it.
func WithRetryable() ReqOption { return func(r *Request) { r.Retryable = true } }

// WithLongBody exempts an upload or download from the timeout of the client; see
// DoLongBody.
func WithLongBody() ReqOption { return func(r *Request) { r.Streaming = true } }

// WithMaxResponseBytes sets the limit for a JSON response.
func WithMaxResponseBytes(limit int64) ReqOption {
	return func(r *Request) { r.MaxResponseBytes = limit }
}

// WithMissingOK treats 404 and 410 as success; see Request.MissingOK.
func WithMissingOK() ReqOption { return func(r *Request) { r.MissingOK = true } }

// Do sends the request, repeats it as the retry policy allows, and returns the
// last response whatever its status. The caller has to close its body.
func (c *Client) Do(ctx context.Context, r Request) (*http.Response, error) {
	idempotent := idempotentMethod(r.Method)
	policy := c.retry
	if r.BodyReader != nil || !idempotent && !r.Retryable {
		policy.MaxAttempts = 1
	}
	for attempt := 1; ; attempt++ {
		req, err := c.build(ctx, r)
		if err != nil {
			return nil, err
		}
		resp, err := c.send(req, r.Streaming)
		delay, again := policy.next(attempt, idempotent, resp, err)
		if !again || ctx.Err() != nil || !execution.AllowRetry(ctx, c.slug) {
			if err != nil {
				return nil, apierror.ProviderTransportError(err, c.providerName)
			}
			return c.refuseRedirect(resp)
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err := backoffSleep(ctx, delay); err != nil {
			return nil, apierror.ProviderTransportError(err, c.providerName)
		}
	}
}

func (c *Client) send(req *http.Request, streaming bool) (*http.Response, error) {
	if streaming {
		return DoLongBody(c.httpClient, req)
	}
	return c.httpClient.Do(req)
}

func (c *Client) refuseRedirect(resp *http.Response) (*http.Response, error) {
	if resp.StatusCode < http.StatusMultipleChoices || resp.StatusCode >= http.StatusBadRequest {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	err := apierror.NewError(http.StatusBadGateway, "provider_error", "provider_redirect_rejected", "", c.providerName+" returned an unexpected redirect.")
	MarkProviderResponseFailure(resp.Body, err)
	return nil, err
}

func idempotentMethod(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete:
		return true
	default:
		return false
	}
}

func (c *Client) build(ctx context.Context, r Request) (*http.Request, error) {
	method := r.Method
	if method == "" {
		method = http.MethodPost
	}
	target := r.Path
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		target = c.baseURL + r.Path
	}
	if len(r.Query) > 0 {
		if strings.Contains(target, "?") {
			target += "&" + r.Query.Encode()
		} else {
			target += "?" + r.Query.Encode()
		}
	}

	var body io.Reader
	if r.BodyReader != nil {
		body = r.BodyReader
	} else if r.Body != nil {
		body = bytes.NewReader(r.Body)
	}

	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("build %s request: %w", strings.ToLower(c.providerName), err)
	}
	if r.BodyReader != nil && r.ContentLength > 0 {
		req.ContentLength = r.ContentLength
	}
	if r.ContentType != "" {
		req.Header.Set("Content-Type", r.ContentType)
	}
	if r.Accept != "" {
		req.Header.Set("Accept", r.Accept)
	}
	for k, v := range c.staticHeaders {
		req.Header.Set(k, v)
	}
	for k, v := range r.Headers {
		req.Header.Set(k, v)
	}
	if c.auth != nil {
		if err := c.auth(req, r.Body); err != nil {
			return nil, err
		}
	}
	return req, nil
}

// JSON marshals in (when non-nil) as the request body, executes the request,
// and decodes a success response into out (when non-nil). Non-2xx responses are
// converted through the provider's ErrorTranslator.
func (c *Client) JSON(ctx context.Context, method, path string, in, out any, mods ...ReqOption) error {
	return c.JSONValidate(ctx, method, path, in, out, nil, mods...)
}

// JSONValidate is JSON with adapter-owned semantic validation executed before
// the response body closes and its provider-health outcome is finalized.
func (c *Client) JSONValidate(ctx context.Context, method, path string, in, out any, validate func() error, mods ...ReqOption) error {
	req, err := c.jsonRequest(method, path, in, mods)
	if err != nil {
		return err
	}
	return c.DoJSON(ctx, req, out, validate)
}

// DoJSON executes a prepared request and handles its response as JSONValidate
// does.
func (c *Client) DoJSON(ctx context.Context, req Request, out any, validate func() error) error {
	req.Accept = cmp.Or(req.Accept, "application/json")
	resp, err := c.Do(ctx, req)
	if err != nil {
		return err
	}
	if req.MissingOK && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) {
		return resp.Body.Close()
	}
	return c.ReadJSON(resp, req.MaxResponseBytes, out, validate)
}

// ReadJSON decodes resp into out (when non-nil), or translates its error
// status, and closes it. A maxBytes of zero means DefaultMaxJSONResponseBytes.
func (c *Client) ReadJSON(resp *http.Response, maxBytes int64, out any, validate func() error) error {
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode >= http.StatusBadRequest:
		return c.ResponseError(resp)
	case resp.StatusCode == http.StatusNoContent:
	case out == nil:
		if err := drainResponse(resp.Body, resp.ContentLength, maxBytes, c.providerName); err != nil {
			return err
		}
	default:
		if err := DecodeJSONResponse(resp.Body, resp.ContentLength, maxBytes, out, c.providerName); err != nil {
			return err
		}
	}
	return ValidateResponse(resp.Body, validate)
}

// Send marshals in (when non-nil) and returns the raw response whatever its
// status. The caller owns and must close resp.Body.
func (c *Client) Send(ctx context.Context, method, path string, in any, mods ...ReqOption) (*http.Response, error) {
	req, err := c.jsonRequest(method, path, in, mods)
	if err != nil {
		return nil, err
	}
	req.Accept = cmp.Or(req.Accept, "application/json")
	return c.Do(ctx, req)
}

// Stream marshals in (when non-nil) and returns the raw response for the caller
// to read (SSE or binary). The caller owns and must close resp.Body. Error
// statuses are translated and the body closed before returning.
func (c *Client) Stream(ctx context.Context, method, path string, in any, mods ...ReqOption) (*http.Response, error) {
	resp, err := c.Send(ctx, method, path, in, append([]ReqOption{WithLongBody()}, mods...)...)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		defer func() { _ = resp.Body.Close() }()
		return nil, c.ResponseError(resp)
	}
	return resp, nil
}

func (c *Client) jsonRequest(method, path string, in any, mods []ReqOption) (Request, error) {
	req := Request{Method: method, Path: path}
	if in != nil {
		payload, err := json.Marshal(in)
		if err != nil {
			return Request{}, fmt.Errorf("marshal %s request: %w", strings.ToLower(c.providerName), err)
		}
		req.Body = payload
		req.ContentType = "application/json"
	}
	for _, mod := range mods {
		mod(&req)
	}
	return req, nil
}

// ResponseError translates an error response into a canonical error, which also
// decides whether the response counts against the provider. It reads, but does
// not close, the response body.
func (c *Client) ResponseError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	var translated *apierror.APIError
	if c.translateErr != nil {
		translated = c.translateErr(c.providerName, resp.StatusCode, resp.Header, body)
	}
	if translated == nil {
		translated = apierror.ProviderAPIError(c.providerName, resp.StatusCode, apierror.ProviderErrorDetails{Body: string(body)})
	}
	if id := upstreamRequestID(resp.Header); id != "" {
		translated.Upstream = strings.TrimSpace(translated.Upstream + " request_id=" + strconv.Quote(id))
	}
	if hint, ok := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()); ok && translated.RetryAfter == 0 {
		translated.RetryAfter = hint
	}
	MarkProviderResponseFailure(resp.Body, translated)
	return translated
}

// upstreamRequestID returns the identifier a provider's support team asks for.
func upstreamRequestID(header http.Header) string {
	for _, name := range []string{"X-Request-Id", "Request-Id", "X-Amzn-Requestid"} {
		if id := header.Get(name); id != "" {
			return id[:min(len(id), 128)]
		}
	}
	return ""
}
