package apierror

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/execution"
)

func TestProviderAPIError(t *testing.T) {
	const secret = "org-internal at vllm.corp.local rejected sk-live-abc"
	tests := []struct {
		name      string
		status    int
		details   ProviderErrorDetails
		want      APIError
		wantClass Class
	}{
		{
			name:      "invalid request explains itself",
			status:    http.StatusBadRequest,
			details:   ProviderErrorDetails{Message: "Prompt is required.", Code: "INVALID_ARGUMENT", Param: "prompt"},
			want:      APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "invalid_argument", Param: "prompt", Message: "Prompt is required."},
			wantClass: ClassFinal,
		},
		{
			name:      "unparsed body stays private",
			status:    http.StatusBadRequest,
			details:   ProviderErrorDetails{Body: "<html>" + secret},
			want:      APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "provider_bad_request", Message: "Acme rejected the request."},
			wantClass: ClassFinal,
		},
		{
			name:      "oversized request",
			status:    http.StatusRequestEntityTooLarge,
			details:   ProviderErrorDetails{Message: "Request exceeds 32 MB.", Type: "request_too_large"},
			want:      APIError{Status: http.StatusRequestEntityTooLarge, Type: "invalid_request_error", Code: "request_too_large", Message: "Request exceeds 32 MB."},
			wantClass: ClassFinal,
		},
		{
			name:      "OpenAI account without credit",
			status:    http.StatusTooManyRequests,
			details:   ProviderErrorDetails{Message: secret, Code: "insufficient_quota"},
			want:      APIError{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "quota_exceeded", Message: "Acme has no quota left for this gateway."},
			wantClass: ClassAccount,
		},
		{
			name:      "Anthropic account without credit",
			status:    http.StatusBadRequest,
			details:   ProviderErrorDetails{Message: "Your credit balance is too low to access the Anthropic API.", Type: "invalid_request_error"},
			want:      APIError{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "quota_exceeded", Message: "Acme has no quota left for this gateway."},
			wantClass: ClassAccount,
		},
		{
			name:      "Anthropic account at the operator's own limit",
			status:    http.StatusBadRequest,
			details:   ProviderErrorDetails{Message: "You have reached your specified API usage limits. You will regain access on 2027-01-01 at 00:00 UTC.", Type: "invalid_request_error"},
			want:      APIError{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "quota_exceeded", Message: "Acme has no quota left for this gateway."},
			wantClass: ClassAccount,
		},
		{
			name:      "Anthropic account at the limit of its tier",
			status:    http.StatusTooManyRequests,
			details:   ProviderErrorDetails{Message: "You have reached your API usage limits: your organization has crossed its monthly API usage threshold.", Type: "rate_limit_error"},
			want:      APIError{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "quota_exceeded", Message: "Acme has no quota left for this gateway."},
			wantClass: ClassAccount,
		},
		{
			name:      "a request that quotes such a limit",
			status:    http.StatusBadRequest,
			details:   ProviderErrorDetails{Message: "Invalid text: You have reached your API usage limits"},
			want:      APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "provider_bad_request", Message: "Invalid text: You have reached your API usage limits"},
			wantClass: ClassFinal,
		},
		{
			name:      "Bedrock account without quota",
			status:    http.StatusBadRequest,
			details:   ProviderErrorDetails{Message: secret, Code: "ServiceQuotaExceededException"},
			want:      APIError{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "quota_exceeded", Message: "Acme has no quota left for this gateway."},
			wantClass: ClassAccount,
		},
		{
			name:      "Mistral does not know the model",
			status:    http.StatusBadRequest,
			details:   ProviderErrorDetails{Message: "Invalid model: old-model", Code: "1500", Type: "invalid_model"},
			want:      APIError{Status: http.StatusBadGateway, Type: "provider_error", Code: "provider_model_unavailable", Message: "Acme does not offer the requested model or resource."},
			wantClass: ClassAccount,
		},
		{
			name:      "OpenAI stops a conversation",
			status:    http.StatusForbidden,
			details:   ProviderErrorDetails{Message: "This request was stopped.", Type: "invalid_request_error", Code: "misalignment_policy_violation"},
			want:      APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "misalignment_policy_violation", Message: "This request was stopped."},
			wantClass: ClassFinal,
		},
		{
			name:      "payment required",
			status:    http.StatusPaymentRequired,
			want:      APIError{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "quota_exceeded", Message: "Acme has no quota left for this gateway."},
			wantClass: ClassAccount,
		},
		{
			name:      "rate limit",
			status:    http.StatusTooManyRequests,
			details:   ProviderErrorDetails{Message: secret, Code: "rate_limit"},
			want:      APIError{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "rate_limit", Message: "Acme is rate limiting the gateway. Try again later."},
			wantClass: ClassTransient,
		},
		{
			name:      "a quoted prompt that mentions quotas",
			status:    http.StatusBadRequest,
			details:   ProviderErrorDetails{Message: "Invalid value: 'explain insufficient_quota and billing_not_active'.", Body: "insufficient balance"},
			want:      APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "provider_bad_request", Message: "Invalid value: 'explain insufficient_quota and billing_not_active'."},
			wantClass: ClassFinal,
		},
		{
			name:      "Gemini rate limit is worded as a quota",
			status:    http.StatusTooManyRequests,
			details:   ProviderErrorDetails{Message: "You exceeded your current quota, please check your plan and billing details.", Status: "RESOURCE_EXHAUSTED"},
			want:      APIError{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "resource_exhausted", Message: "Acme is rate limiting the gateway. Try again later."},
			wantClass: ClassTransient,
		},
		{
			name:      "rejected credential",
			status:    http.StatusUnauthorized,
			details:   ProviderErrorDetails{Message: secret, Code: "invalid_api_key"},
			want:      APIError{Status: http.StatusBadGateway, Type: "provider_error", Code: "provider_auth_failed", Message: "Acme rejected the gateway's credentials."},
			wantClass: ClassAccount,
		},
		{
			name:      "denied access",
			status:    http.StatusForbidden,
			details:   ProviderErrorDetails{Message: secret},
			want:      APIError{Status: http.StatusBadGateway, Type: "provider_error", Code: "provider_auth_failed", Message: "Acme denied the gateway access to this model or operation."},
			wantClass: ClassAccount,
		},
		{
			name:      "unknown model",
			status:    http.StatusNotFound,
			details:   ProviderErrorDetails{Message: secret, Code: "model_not_found"},
			want:      APIError{Status: http.StatusBadGateway, Type: "provider_error", Code: "provider_model_unavailable", Message: "Acme does not offer the requested model or resource."},
			wantClass: ClassAccount,
		},
		{
			name:      "server failure",
			status:    http.StatusServiceUnavailable,
			details:   ProviderErrorDetails{Message: secret},
			want:      APIError{Status: http.StatusBadGateway, Type: "provider_error", Code: "provider_server_error", Message: "Acme failed to process the request."},
			wantClass: ClassTransient,
		},
		{
			name:      "request timeout",
			status:    http.StatusRequestTimeout,
			want:      APIError{Status: http.StatusGatewayTimeout, Type: "timeout_error", Code: "provider_timeout", Message: "Acme timed out."},
			wantClass: ClassTransient,
		},
		{
			name:      "unexpected status",
			status:    http.StatusConflict,
			details:   ProviderErrorDetails{Message: secret, Code: "conflict"},
			want:      APIError{Status: http.StatusBadGateway, Type: "provider_error", Code: "conflict", Message: "Acme returned an unexpected error."},
			wantClass: ClassTransient,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ProviderAPIError("Acme", test.status, test.details)
			if !strings.Contains(got.Upstream, fmt.Sprintf("status=%d", test.status)) {
				t.Errorf("Upstream = %q, want the provider's status", got.Upstream)
			}
			if class := got.Class(); class != test.wantClass {
				t.Errorf("Class() = %v, want %v", class, test.wantClass)
			}
			got.Upstream = ""
			if *got != test.want {
				t.Errorf("ProviderAPIError() = %#v\nwant %#v", *got, test.want)
			}
		})
	}
}

func TestInvalidRequestAndResponse(t *testing.T) {
	request, response := InvalidRequest("missing_model", "model", "Name a model."), InvalidResponse("Acme returned nothing.")
	if request.Status != http.StatusBadRequest || request.Class() != ClassFinal || request.Param != "model" {
		t.Errorf("InvalidRequest() = %#v", request)
	}
	if response.Status != http.StatusBadGateway || response.Class() != ClassTransient {
		t.Errorf("InvalidResponse() = %#v", response)
	}
}

func TestProviderAPIErrorKeepsQuotedCredentialsOutOfDiagnostics(t *testing.T) {
	const key = "sk-live-0123456789"
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		got := ProviderAPIError("Acme", status, ProviderErrorDetails{
			Message: "Incorrect API key provided: " + key,
			Body:    `{"error":{"message":"Incorrect API key provided: ` + key + `"}}`,
			Code:    "invalid_api_key",
		})
		if strings.Contains(got.Upstream, key) {
			t.Fatalf("status %d: Upstream = %q contains the credential", status, got.Upstream)
		}
		if !strings.Contains(got.Upstream, "code=invalid_api_key") {
			t.Fatalf("status %d: Upstream = %q, want the provider's code", status, got.Upstream)
		}
	}
}

// Operators find out from the log what a provider has said.
func TestUpstreamRepeatsTheErrorOfTheProvider(t *testing.T) {
	complete := ProviderErrorDetails{Code: "Bad Model", Type: "invalid_request_error", Message: " No such model.", Body: "{}"}
	for name, test := range map[string]struct {
		got  *APIError
		want string
	}{
		"all members":    {ProviderAPIError("Acme", http.StatusBadRequest, complete), `status=400 code=bad_model type=invalid_request_error message="No such model."`},
		"no known shape": {ProviderAPIError("Acme", http.StatusBadGateway, ProviderErrorDetails{Body: "<html>"}), `status=502 message="<html>"`},
		"empty":          {ProviderAPIError("Acme", http.StatusBadGateway, ProviderErrorDetails{}), "status=502"},
		"in a stream":    {ProviderReportedError("Acme", ProviderErrorDetails{Type: "odd", Message: "boom"}), `type=odd message="boom"`},
	} {
		if test.got.Upstream != test.want {
			t.Errorf("%s: Upstream = %q, want %q", name, test.got.Upstream, test.want)
		}
	}
}

func TestProviderAPIErrorExposesOnlyMachineCodes(t *testing.T) {
	for upstream, want := range map[string]string{
		"INVALID_ARGUMENT":           "invalid_argument",
		"context length exceeded":    "context_length_exceeded",
		"400":                        "provider_bad_request",
		"see http://10.0.0.1/errors": "provider_bad_request",
		strings.Repeat("x", 65):      "provider_bad_request",
		"ValidationException":        "validationexception",
		"model.not-available_1":      "model.not-available_1",
		"\"quoted\"":                 "provider_bad_request",
	} {
		if got := ProviderAPIError("Acme", http.StatusBadRequest, ProviderErrorDetails{Code: upstream}).Code; got != want {
			t.Errorf("code %q became %q, want %q", upstream, got, want)
		}
	}
}

func TestProviderAPIErrorBoundsUpstreamText(t *testing.T) {
	got := ProviderAPIError("Acme", http.StatusBadRequest, ProviderErrorDetails{Message: strings.Repeat("é", 100_000)})
	if runes := len([]rune(got.Message)); runes > maxClientMessageRunes+1 {
		t.Errorf("client message has %d runes", runes)
	}
	if runes := len([]rune(got.Upstream)); runes > maxUpstreamDetailRunes+64 {
		t.Errorf("diagnostic has %d runes", runes)
	}
}

func TestProviderReportedErrorMatchesHTTPClassification(t *testing.T) {
	tests := []struct {
		name     string
		details  ProviderErrorDetails
		wantCode string
		want     Class
	}{
		{"OpenAI code", ProviderErrorDetails{Code: "rate_limit_exceeded", Type: "tokens"}, "rate_limit_exceeded", ClassTransient},
		{"exhausted quota", ProviderErrorDetails{Code: "insufficient_quota"}, "quota_exceeded", ClassAccount},
		{"unpaid account", ProviderErrorDetails{Type: "billing_error"}, "quota_exceeded", ClassAccount},
		{"filtered prompt", ProviderErrorDetails{Code: "content_filter"}, "content_filter", ClassFinal},
		{"code of a policy", ProviderErrorDetails{Code: "cyber_policy"}, "cyber_policy", ClassFinal},
		{"refusal with a status", ProviderErrorDetails{Code: "403", Type: "refusal"}, "refusal", ClassFinal},
		{"OpenAI type", ProviderErrorDetails{Type: "server_error"}, "provider_server_error", ClassTransient},
		{"numeric code", ProviderErrorDetails{Code: "429"}, "provider_rate_limit", ClassTransient},
		{"smallest status", ProviderErrorDetails{Code: "400"}, "provider_bad_request", ClassFinal},
		{"largest status", ProviderErrorDetails{Code: "599"}, "provider_server_error", ClassTransient},
		{"status of a success", ProviderErrorDetails{Code: "200"}, "provider_stream_error", ClassTransient},
		{"number that is no status", ProviderErrorDetails{Code: "1001"}, "provider_stream_error", ClassTransient},
		{"Gemini status", ProviderErrorDetails{Code: "503", Status: "UNAVAILABLE"}, "provider_server_error", ClassTransient},
		{"Anthropic overload", ProviderErrorDetails{Type: "overloaded_error"}, "provider_server_error", ClassTransient},
		{"context length", ProviderErrorDetails{Code: "context_length_exceeded", Type: "invalid_request_error"}, "context_length_exceeded", ClassFinal},
		{"rejected credential", ProviderErrorDetails{Type: "authentication_error"}, "provider_auth_failed", ClassAccount},
		{"unknown", ProviderErrorDetails{Message: "boom"}, "provider_stream_error", ClassTransient},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ProviderReportedError("Acme", test.details)
			if got.Code != test.wantCode || got.Class() != test.want {
				t.Fatalf("got code %q class %v, want %q %v", got.Code, got.Class(), test.wantCode, test.want)
			}
		})
	}
}

// These are the codes of failed responses that OpenAI documents. Those about the content
// must not count against the provider, because one project could stop the others with them.
func TestCodesOfFailedResponses(t *testing.T) {
	for class, codes := range map[Class][]string{
		ClassTransient: {"server_error", "rate_limit_exceeded", "vector_store_timeout", "data_residency_mismatch"},
		ClassFinal: {
			"invalid_prompt", "bio_policy", "misalignment_policy_violation", "invalid_image", "invalid_image_format", "invalid_base64_image",
			"invalid_image_url", "image_too_large", "image_too_small", "image_parse_error", "image_content_policy_violation", "invalid_image_mode",
			"image_file_too_large", "unsupported_image_media_type", "empty_image_file", "failed_to_download_image", "image_file_not_found",
		},
	} {
		for _, code := range codes {
			if got := ProviderReportedError("Acme", ProviderErrorDetails{Code: code}); got.Class() != class {
				t.Errorf("%s: %d %s is %v, want %v", code, got.Status, got.Code, got.Class(), class)
			}
		}
	}
}

func TestProviderTransportError(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantType   string
		wantCode   string
		wantClass  Class
	}{
		{"deadline", context.DeadlineExceeded, http.StatusGatewayTimeout, "timeout_error", "provider_timeout", ClassTransient},
		{"network timeout", timeoutNetError{}, http.StatusGatewayTimeout, "timeout_error", "provider_timeout", ClassTransient},
		{"network failure", errors.New("connection refused"), http.StatusBadGateway, "provider_error", "provider_transport_error", ClassTransient},
		{"no cause", nil, http.StatusBadGateway, "provider_error", "provider_transport_error", ClassTransient},
		{"attempt budget", execution.ErrAttemptBudgetExhausted, http.StatusServiceUnavailable, "provider_error", "provider_attempt_budget_exhausted", ClassFinal},
		{"local admission", execution.ErrProviderAdmissionRejected, http.StatusServiceUnavailable, "provider_error", "provider_unavailable", ClassRefused},
		{"idle stream", execution.ErrStreamIdleTimeout, http.StatusGatewayTimeout, "timeout_error", "provider_stream_idle_timeout", ClassTransient},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ProviderTransportError(test.err, "Acme")
			if got.Status != test.wantStatus || got.Type != test.wantType || got.Code != test.wantCode {
				t.Fatalf("got %d %s %s", got.Status, got.Type, got.Code)
			}
			if class := got.Class(); class != test.wantClass {
				t.Fatalf("Class() = %v, want %v", class, test.wantClass)
			}
		})
	}
}

func TestProviderTransportErrorDescribesFailureWithoutURL(t *testing.T) {
	got := ProviderTransportError(&url.Error{Op: "Post", URL: "https://api.example.com/v1?key=secret", Err: errors.New("connection refused")}, "Acme")
	if got.Upstream != "connection refused" {
		t.Fatalf("Upstream = %q", got.Upstream)
	}
}

func TestClassOfLocalErrors(t *testing.T) {
	var none *APIError
	if none.Class() != ClassFinal {
		t.Error("nil error must be final")
	}
	if NewError(http.StatusBadRequest, "invalid_request_error", "invalid_role", "", "").Class().Failover() {
		t.Error("a request error must not fail over")
	}
	if From(errors.New("db password")).Message != "An internal error occurred." {
		t.Error("From must not reveal an unknown error")
	}
}

type timeoutNetError struct{}

func (timeoutNetError) Error() string   { return "timeout" }
func (timeoutNetError) Timeout() bool   { return true }
func (timeoutNetError) Temporary() bool { return false }

var _ net.Error = timeoutNetError{}
