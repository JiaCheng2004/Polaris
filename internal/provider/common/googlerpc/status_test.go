package googlerpc

import (
	"net/http"
	"testing"
	"time"
)

func TestTranslateError(t *testing.T) {
	tests := []struct {
		name           string
		status         int
		body           string
		wantCode       string
		wantRetryAfter time.Duration
	}{
		{
			name:     "rejected key is not the client's fault",
			status:   http.StatusBadRequest,
			body:     `{"error":{"code":400,"message":"API key not valid.","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID"}]}}`,
			wantCode: "provider_auth_failed",
		},
		{
			name:           "retry delay is kept",
			status:         http.StatusTooManyRequests,
			body:           `{"error":{"code":429,"message":"You exceeded your current quota.","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"35s"}]}}`,
			wantCode:       "resource_exhausted",
			wantRetryAfter: 35 * time.Second,
		},
		{name: "invalid argument", status: http.StatusBadRequest, body: `{"error":{"code":400,"message":"Bad.","status":"INVALID_ARGUMENT"}}`, wantCode: "invalid_argument"},
		{name: "project without billing", status: http.StatusBadRequest, body: `{"error":{"code":400,"message":"Please enable billing.","status":"FAILED_PRECONDITION"}}`, wantCode: "provider_misconfigured"},
		{name: "not JSON", status: http.StatusBadGateway, body: `<html>`, wantCode: "provider_server_error"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := TranslateError("Google", test.status, nil, []byte(test.body))
			if got.Code != test.wantCode || got.RetryAfter != test.wantRetryAfter {
				t.Fatalf("code = %q, retry after = %v", got.Code, got.RetryAfter)
			}
		})
	}
}

func TestReported(t *testing.T) {
	for want, status := range map[string]Status{
		"provider_server_error":  {Code: 503, Status: "UNAVAILABLE", Message: "overloaded"},
		"provider_stream_error":  {Message: "?"},
		"invalid_argument":       {Code: 3, Message: "Bad prompt."}, // the number of an RPC code
		"resource_exhausted":     {Code: 8, Message: "Quota exceeded."},
		"provider_misconfigured": {Code: 9, Message: "Enable billing."},
	} {
		if got := status.Reported("Google"); got.Code != want {
			t.Errorf("%+v: code = %q, want %q", status, got.Code, want)
		}
	}
	if got := (Status{Code: 99}).Reported("Google"); got.Code != "provider_stream_error" {
		t.Errorf("unknown code: %q", got.Code)
	}
}
