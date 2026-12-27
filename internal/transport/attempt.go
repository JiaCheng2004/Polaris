package transport

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/gorilla/websocket"
)

// WrapHTTPClient returns a copy of client whose every round trip spends one of
// the request's outbound attempts and stays within its deadlines. That covers
// redirects as well, and requests made outside Client.Do.
func WrapHTTPClient(client *http.Client) *http.Client {
	return wrapHTTPClient(client, "")
}

// wrapHTTPClient also makes the round trips pass the gate of provider and
// report their outcome to it, unless provider is empty.
func wrapHTTPClient(client *http.Client, provider string) *http.Client {
	if client == nil {
		client = &http.Client{}
	}
	wrapped := *client
	// The round tripper enforces the timeout instead. http.Client would hide the
	// response body in a type that MarkProviderResponseFailure cannot reach, and
	// DoLongBody has to be able to switch the timeout off.
	wrapped.Timeout = 0
	wrapped.Transport = wrapRoundTripper(client.Transport, provider, client.Timeout)
	return &wrapped
}

// WrapRoundTripper is WrapHTTPClient for libraries that accept only a transport.
func WrapRoundTripper(next http.RoundTripper) http.RoundTripper {
	return wrapRoundTripper(next, "", 0)
}

func wrapRoundTripper(next http.RoundTripper, provider string, timeout time.Duration) http.RoundTripper {
	if wrapped, ok := next.(*attemptRoundTripper); ok {
		// One round trip is one attempt, however often it was wrapped.
		merged := *wrapped
		if provider != "" {
			merged.provider = provider
		}
		if timeout > 0 {
			merged.timeout = timeout
		}
		return &merged
	}
	if next == nil {
		next = http.DefaultTransport
	}
	return &attemptRoundTripper{next: next, provider: provider, timeout: timeout}
}

type attemptRoundTripper struct {
	next     http.RoundTripper
	provider string        // empty for requests that serve no provider
	timeout  time.Duration // for the whole exchange, or 0
}

// CloseIdleConnections lets the method of http.Client reach the wrapped transport.
func (t *attemptRoundTripper) CloseIdleConnections() {
	if transport, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		transport.CloseIdleConnections()
	}
}

func (t *attemptRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	attempt, err := execution.Begin(req.Context(), t.provider)
	if err != nil {
		return nil, &notDispatchedError{err: err}
	}
	ctx, cancel := t.limit(req.Context())
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})

	resp, err := t.next.RoundTrip(req.WithContext(ctx))
	if err != nil {
		if connected.Load() {
			attempt.Fail(err)
		} else {
			attempt.FailUnreachable(err)
			err = &unreachableError{err: err}
		}
		attempt.Finish()
		cancel()
		return nil, err
	}
	attempt.Responded(resp.StatusCode)
	if resp.Body == nil {
		resp.Body = http.NoBody
	}
	resp.Body = &attemptBody{
		ReadCloser: execution.WrapResponseBody(req.Context(), resp.Body),
		attempt:    attempt,
		streaming:  resp.StatusCode < http.StatusMultipleChoices && isEventStream(resp.Header),
		cancel:     cancel,
	}
	return resp, nil
}

// limit applies the timeout of the client and the deadline of the gateway
// request, which also holds for contexts that were detached from it.
func (t *attemptRoundTripper) limit(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancelBound := execution.BoundContext(ctx)
	if t.timeout <= 0 || hasLongBody(ctx) {
		return bounded, cancelBound
	}
	limited, cancelTimeout := context.WithTimeout(bounded, t.timeout)
	return limited, func() {
		cancelTimeout()
		cancelBound()
	}
}

// isEventStream reports whether the response delivers events until the model has
// finished, instead of arriving at once.
func isEventStream(header http.Header) bool {
	mediaType, _, _ := mime.ParseMediaType(header.Get("Content-Type"))
	switch mediaType {
	case "text/event-stream", "application/vnd.amazon.eventstream", "application/x-ndjson":
		return true
	}
	return false
}

// notDispatchedError marks a request that the gateway refused to send.
type notDispatchedError struct{ err error }

func (e *notDispatchedError) Error() string { return e.err.Error() }
func (e *notDispatchedError) Unwrap() error { return e.err }

func isNotDispatched(err error) bool {
	var target *notDispatchedError
	return errors.As(err, &target)
}

// unreachableError marks a request that was not sent because no connection
// could be made.
type unreachableError struct{ err error }

func (e *unreachableError) Error() string { return e.err.Error() }
func (e *unreachableError) Unwrap() error { return e.err }

func isUnreachable(err error) bool {
	var target *unreachableError
	return errors.As(err, &target)
}

// attemptBody ends the attempt when the response has been read. A complete body
// can still be invalid, so the outcome is not known before Close.
type attemptBody struct {
	io.ReadCloser
	attempt   *execution.Attempt
	streaming bool
	cancel    context.CancelFunc
	closing   sync.Once
	closeErr  error
}

func (b *attemptBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 && b.streaming {
		b.streaming = false
		b.attempt.Streaming()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		b.attempt.Fail(err)
	}
	return n, err
}

func (b *attemptBody) Close() error {
	b.closing.Do(func() {
		b.closeErr = b.ReadCloser.Close()
		b.attempt.Finish()
		b.cancel()
	})
	return b.closeErr
}

// MarkProviderResponseFailure implements ResponseFailureMarker.
func (b *attemptBody) MarkProviderResponseFailure(err error) { b.attempt.Fail(err) }

// ResponseFailureMarker is implemented by response bodies that belong to a
// provider attempt.
type ResponseFailureMarker interface {
	MarkProviderResponseFailure(error)
}

// MarkProviderResponseFailure records that the provider answered with something
// the adapter cannot accept. It has to happen before body is closed, and does
// nothing for bodies that belong to no attempt.
func MarkProviderResponseFailure(body io.Reader, err error) {
	if marker, ok := body.(ResponseFailureMarker); ok {
		marker.MarkProviderResponseFailure(err)
	}
}

// DialWebSocket opens a WebSocket connection to provider. The connection counts
// as one attempt, which the caller has to finish after closing it. If the
// provider refused the handshake, the response is returned with the error.
func DialWebSocket(ctx context.Context, provider string, dialer *websocket.Dialer, url string, header http.Header) (*websocket.Conn, *execution.Attempt, *http.Response, error) {
	attempt, err := execution.Begin(ctx, provider)
	if err != nil {
		return nil, nil, nil, &notDispatchedError{err: err}
	}
	conn, resp, err := dialer.DialContext(ctx, url, header)
	if err == nil {
		attempt.Responded(resp.StatusCode)
		attempt.Streaming()
		return conn, attempt, resp, nil
	}
	if resp == nil {
		attempt.FailUnreachable(err)
	} else {
		attempt.Responded(resp.StatusCode)
		if resp.StatusCode < http.StatusBadRequest {
			attempt.Fail(err)
		}
	}
	attempt.Finish()
	return nil, nil, resp, err
}
