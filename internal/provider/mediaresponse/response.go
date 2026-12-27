// Package mediaresponse provides allocation bounds for provider responses that
// cannot use the JSON transport helper, such as synthesized audio and rendered
// video assets.
package mediaresponse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	// DefaultAudioBytes permits ordinary synthesized audio while preventing a
	// provider or intermediary from turning one request into unbounded memory.
	DefaultAudioBytes int64 = 64 << 20
	// DefaultTranscriptBytes bounds provider transcript envelopes and text.
	DefaultTranscriptBytes int64 = 16 << 20
	// DefaultMetadataBytes bounds asynchronous job status envelopes.
	DefaultMetadataBytes int64 = 8 << 20
	// DefaultVideoBytes matches the largest supported generated-video response.
	// The streaming asset contract enforces it before and during transfer without
	// allocating the complete response.
	DefaultVideoBytes int64 = 512 << 20
)

// EffectiveLimit returns configured when it is positive, otherwise fallback.
// Adapter tests and specialized provider implementations can select a stricter
// limit without introducing an unbounded zero-value path.
func EffectiveLimit(configured, fallback int64) int64 {
	if configured > 0 {
		return configured
	}
	return fallback
}

// ValidateContentType rejects an explicitly declared response type that does
// not match an allowed exact media type or type prefix (for example "audio/").
// An absent header is left to the adapter's provider-specific fallback.
func ValidateContentType(raw, provider, kind string, allowed ...string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err == nil {
		mediaType = strings.ToLower(strings.TrimSpace(mediaType))
		for _, candidate := range allowed {
			candidate = strings.ToLower(strings.TrimSpace(candidate))
			if strings.HasSuffix(candidate, "/") && strings.HasPrefix(mediaType, candidate) || mediaType == candidate {
				return nil
			}
		}
	}
	return apierror.NewError(
		http.StatusBadGateway,
		"provider_error",
		"provider_media_type_invalid",
		"",
		fmt.Sprintf("%s returned an unsupported media type for its %s.", provider, kind),
	)
}

// Read returns the body of a successful response, provided that its media type is
// one of allowed and its size within maxBytes. It translates an error status. The
// caller closes the response, after any validation of its own.
func Read(client *transport.Client, resp *http.Response, kind string, maxBytes int64, allowed ...string) ([]byte, error) {
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, client.ResponseError(resp)
	}
	if err := ValidateContentType(resp.Header.Get("Content-Type"), client.ProviderName(), kind, allowed...); err != nil {
		transport.MarkProviderResponseFailure(resp.Body, err)
		return nil, err
	}
	return ReadAll(resp.Body, resp.ContentLength, maxBytes, client.ProviderName(), kind)
}

// ReadAll reads at most maxBytes and returns a canonical, structured provider
// error if Content-Length or the streamed body crosses the bound.
func ReadAll(body io.Reader, contentLength, maxBytes int64, provider, kind string) ([]byte, error) {
	var payload []byte
	var err error
	if contentLength <= maxBytes {
		payload, err = io.ReadAll(io.LimitReader(body, maxBytes+1))
	}
	switch {
	case err != nil:
		err = readError(err, provider, kind)
	case max(contentLength, int64(len(payload))) > maxBytes:
		err = TooLarge(provider, kind, maxBytes)
	default:
		return payload, nil
	}
	transport.MarkProviderResponseFailure(body, err)
	return nil, err
}

// readError explains why a response did not arrive as a whole.
func readError(err error, provider, kind string) error {
	if errors.Is(err, execution.ErrStreamIdleTimeout) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return apierror.ProviderTransportError(err, provider)
	}
	return apierror.InvalidResponse(fmt.Sprintf("%s returned an unreadable %s.", provider, kind))
}

// TooLarge builds the stable error returned for all oversized successful media
// responses. Details contain only the local policy bound, never provider data.
func TooLarge(provider, kind string, maxBytes int64) *apierror.APIError {
	return apierror.NewError(
		http.StatusBadGateway,
		"provider_error",
		"provider_response_too_large",
		"",
		fmt.Sprintf("%s returned a %s larger than the configured limit.", provider, kind),
	).WithDetails(map[string]any{
		"limit_bytes":   maxBytes,
		"response_kind": kind,
	})
}
