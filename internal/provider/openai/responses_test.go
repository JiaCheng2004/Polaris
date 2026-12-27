package openai

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const responsesDelta = `data: {"type":"response.output_text.delta","delta":"hello"}` + "\n\n"

func decodeResponses(body string) (int, error) {
	dst := make(chan modality.NativeJSONStreamEvent, 8)
	err := decodeResponsesStream(context.Background(), "OpenAI", strings.NewReader(body), "openai/model", dst)
	return len(dst), err
}

func TestResponsesStreamEndsOnlyWithATerminalEvent(t *testing.T) {
	for name, body := range map[string]string{
		"closed after a delta": responsesDelta,
		"done marker instead":  responsesDelta + "data: [DONE]\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			events, err := decodeResponses(body)
			var apiErr *apierror.APIError
			if !errors.As(err, &apiErr) || apiErr.Code != "provider_incomplete_stream" {
				t.Fatalf("error = %#v, want provider_incomplete_stream", err)
			}
			if events != 1 {
				t.Fatalf("delivered %d events, want the delta", events)
			}
		})
	}
	for _, terminal := range []string{"response.completed", "response.incomplete"} {
		t.Run(terminal, func(t *testing.T) {
			events, err := decodeResponses(responsesDelta + `data: {"type":"` + terminal + `","response":{"id":"resp_1"}}` + "\n\n")
			if err != nil || events != 2 {
				t.Fatalf("delivered %d events, error = %v", events, err)
			}
		})
	}
}

func TestResponsesStreamReportsFailuresWithTheirClass(t *testing.T) {
	for name, tc := range map[string]struct {
		event  string
		status int
		code   string
		class  apierror.Class
	}{
		"failed response": {
			`{"type":"response.failed","response":{"id":"r","error":{"code":"server_error","message":"internal"}}}`,
			http.StatusBadGateway, "provider_server_error", apierror.ClassTransient,
		},
		"failed response without a reason": {
			`{"type":"response.failed","response":{"id":"r"}}`,
			http.StatusBadGateway, "provider_stream_error", apierror.ClassTransient,
		},
		"flat error event": {
			`{"type":"error","code":"rate_limit_exceeded","message":"slow down","param":null}`,
			http.StatusTooManyRequests, "rate_limit_exceeded", apierror.ClassTransient,
		},
		"nested error event": {
			`{"type":"error","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"too long"}}`,
			http.StatusBadRequest, "context_length_exceeded", apierror.ClassFinal,
		},
	} {
		t.Run(name, func(t *testing.T) {
			events, err := decodeResponses(responsesDelta + "data: " + tc.event + "\n\n")
			var apiErr *apierror.APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("error = %v, want an API error", err)
			}
			if apiErr.Status != tc.status || apiErr.Code != tc.code || apiErr.Class() != tc.class {
				t.Fatalf("got %d %s (%v), want %d %s (%v)", apiErr.Status, apiErr.Code, apiErr.Class(), tc.status, tc.code, tc.class)
			}
			if events != 1 {
				t.Fatalf("delivered %d events, want only the delta before the failure", events)
			}
		})
	}
}
