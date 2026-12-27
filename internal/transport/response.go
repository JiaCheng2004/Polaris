package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
)

// DefaultMaxJSONResponseBytes limits JSON responses without a limit of their own.
const DefaultMaxJSONResponseBytes int64 = 64 << 20

// ResponseTooLargeError reports a response of the given kind that exceeds the
// limit for its operation.
func ResponseTooLargeError(provider, kind string, maxBytes int64) *apierror.APIError {
	message := fmt.Sprintf("%s returned a %s larger than the configured limit.", provider, kind)
	return apierror.NewError(http.StatusBadGateway, "provider_error", "provider_response_too_large", "", message).
		WithDetails(map[string]any{"limit_bytes": maxBytes, "response_kind": kind})
}

// DecodeJSONResponse decodes a complete JSON document of at most maxBytes. It
// refuses repeated object keys and anything that follows the document, and
// counts a failure against the provider.
func DecodeJSONResponse(body io.Reader, contentLength, maxBytes int64, out any, provider string) error {
	payload, err := readResponse(body, contentLength, maxBytes, provider, "JSON response", io.ReadAll)
	if err != nil {
		return err
	}
	if err := jsonstrict.UnmarshalKnown(payload, out); err != nil {
		invalid := apierror.InvalidResponse(provider + " returned an invalid JSON response.")
		invalid.Upstream = err.Error()
		MarkProviderResponseFailure(body, invalid)
		return invalid
	}
	return nil
}

// drainResponse reads a response nobody needs, so that a truncated or endless
// one is noticed and the connection can be reused.
func drainResponse(body io.Reader, contentLength, maxBytes int64, provider string) error {
	_, err := readResponse(body, contentLength, maxBytes, provider, "response", func(limited io.Reader) (struct{}, error) {
		_, err := io.Copy(io.Discard, limited)
		return struct{}{}, err
	})
	return err
}

func readResponse[T any](body io.Reader, contentLength, maxBytes int64, provider, kind string, read func(io.Reader) (T, error)) (T, error) {
	var none T
	if maxBytes <= 0 {
		maxBytes = DefaultMaxJSONResponseBytes
	}
	fail := func(err error) (T, error) {
		MarkProviderResponseFailure(body, err)
		return none, err
	}
	if contentLength > maxBytes {
		return fail(ResponseTooLargeError(provider, kind, maxBytes))
	}
	limited := &io.LimitedReader{R: body, N: maxBytes + 1}
	content, err := read(limited)
	switch {
	case errors.Is(err, execution.ErrStreamIdleTimeout), errors.Is(err, context.DeadlineExceeded):
		return fail(apierror.ProviderTransportError(err, provider))
	case err != nil:
		unreadable := apierror.InvalidResponse(provider + " returned an unreadable " + kind + ".")
		unreadable.Upstream = err.Error()
		return fail(unreadable)
	case limited.N == 0:
		return fail(ResponseTooLargeError(provider, kind, maxBytes))
	}
	return content, nil
}

// ValidateResponse runs validate, if there is one, while a failure can still
// count against the provider, which is before body is closed.
func ValidateResponse(body io.Reader, validate func() error) error {
	if validate == nil {
		return nil
	}
	err := validate()
	if err != nil {
		MarkProviderResponseFailure(body, err)
	}
	return err
}
