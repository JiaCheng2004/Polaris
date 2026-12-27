// Package streaming runs provider stream decoders. It owns the goroutine, the
// upstream body, and the channel, so an adapter only has to decode.
package streaming

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// Decode runs decode in its own goroutine and returns the channel it delivers
// to. When decode fails, failure(err) becomes the last value and the failure
// counts against the provider's health. Decode closes body and the channel.
func Decode[T any](ctx context.Context, provider string, body io.ReadCloser, failure func(error) T, decode func(dst chan<- T) error) <-chan T {
	stream := make(chan T)
	go func() {
		defer close(stream)
		defer func() { _ = body.Close() }()
		if err := contained(provider, func() error { return decode(stream) }); err != nil {
			transport.MarkProviderResponseFailure(body, err)
			_ = Send(ctx, stream, failure(err))
		}
	}()
	return stream
}

// Send delivers value unless the consumer has gone. A decoder must never stay
// blocked on a consumer after its request or hedge attempt was cancelled.
func Send[T any](ctx context.Context, dst chan<- T, value T) error {
	select {
	case dst <- value:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ReadEvents calls handle for every event of an SSE body until handle reports
// that the response is complete. It returns false when the body ended first.
func ReadEvents(provider string, body io.Reader, handle func(name string, data []byte) (complete bool, err error)) (bool, error) {
	reader := transport.NewSSEReader(body)
	for {
		frame, err := reader.Next()
		switch {
		case errors.Is(err, io.EOF):
			return false, nil
		case errors.Is(err, transport.ErrSSEEventTooLarge):
			return false, transport.ResponseTooLargeError(provider, "stream event", int64(transport.DefaultMaxSSEEventBytes))
		case err != nil:
			return false, apierror.ProviderTransportError(err, provider)
		}
		data := strings.TrimSpace(frame.Data)
		if data == "" {
			continue
		}
		if complete, err := handle(frame.Event, []byte(data)); complete || err != nil {
			return complete, err
		}
	}
}

// Incomplete reports a stream that ended before the response was complete.
func Incomplete(provider string) *apierror.APIError {
	return apierror.NewError(http.StatusBadGateway, "provider_error", "provider_incomplete_stream", "", provider+" closed the response stream before it was complete.")
}

// Malformed reports a stream event that could not be decoded.
func Malformed(provider string, cause error) *apierror.APIError {
	malformed := apierror.NewError(http.StatusBadGateway, "provider_error", "provider_stream_error", "", provider+" returned an invalid response stream event.")
	malformed.Upstream = cause.Error()
	return malformed
}

// contained turns a panic into an error. The HTTP server recovers only the
// goroutine that serves the request, so a panic in a decoder would otherwise
// end the process and every other request with it.
func contained(provider string, decode func() error) (err error) {
	defer func() {
		if cause := recover(); cause != nil {
			slog.Error("provider stream decoder panicked", "provider", provider, "panic", cause, "stack", string(debug.Stack()))
			err = apierror.InvalidResponse(provider + " returned a stream that could not be decoded.")
		}
	}()
	return decode()
}
