package mediaresponse

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
)

func TestReadAllEnforcesDeclaredAndStreamedBounds(t *testing.T) {
	tests := []struct {
		name          string
		contentLength int64
		body          string
	}{
		{name: "declared", contentLength: 5, body: "ok"},
		{name: "streamed", contentLength: -1, body: "12345"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload, err := ReadAll(strings.NewReader(test.body), test.contentLength, 4, "TestProvider", "audio response")
			if payload != nil {
				t.Fatalf("ReadAll() payload = %q, want nil", payload)
			}
			var apiErr *apierror.APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("ReadAll() error = %T %v, want APIError", err, err)
			}
			if apiErr.Code != "provider_response_too_large" {
				t.Fatalf("ReadAll() code = %q", apiErr.Code)
			}
			details, ok := apiErr.Details.(map[string]any)
			if !ok || details["limit_bytes"] != int64(4) || details["response_kind"] != "audio response" {
				t.Fatalf("ReadAll() details = %#v", apiErr.Details)
			}
		})
	}
}

func TestReadAllAcceptsExactLimit(t *testing.T) {
	payload, err := ReadAll(strings.NewReader("1234"), 4, 4, "TestProvider", "response")
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if string(payload) != "1234" {
		t.Fatalf("ReadAll() payload = %q", payload)
	}
}

func TestReadAllPreservesTransferTimeoutClassification(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		code string
	}{
		{name: "idle", err: execution.ErrStreamIdleTimeout, code: "provider_stream_idle_timeout"},
		{name: "absolute deadline", err: context.DeadlineExceeded, code: "provider_timeout"},
		{name: "broken off", err: io.ErrUnexpectedEOF, code: "provider_invalid_response"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := ReadAll(errorReader{err: test.err}, -1, 4, "TestProvider", "video asset")
			var apiErr *apierror.APIError
			if !errors.As(err, &apiErr) || apiErr.Code != test.code {
				t.Fatalf("ReadAll() error = %T %v, want code %q", err, err, test.code)
			}
		})
	}
}

func TestValidateContentType(t *testing.T) {
	for _, value := range []string{"", "video/mp4", "video/mp4; codecs=h264", "application/octet-stream"} {
		if err := ValidateContentType(value, "TestProvider", "video asset", "video/", "application/octet-stream"); err != nil {
			t.Fatalf("ValidateContentType(%q) error = %v", value, err)
		}
	}
	err := ValidateContentType("text/html", "TestProvider", "video asset", "video/", "application/octet-stream")
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "provider_media_type_invalid" {
		t.Fatalf("ValidateContentType() error = %T %#v", err, err)
	}
}

type errorReader struct {
	err error
}

func (r errorReader) Read([]byte) (int, error) {
	return 0, r.err
}

var _ io.Reader = errorReader{}
