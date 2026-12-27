package openaicompat

import (
	"net/http"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

func TestTranslateError(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		status  int
		body    string
		want    int
		code    string
		class   apierror.Class
		message string
	}{
		"OpenAI": {
			http.StatusBadRequest, `{"error":{"message":"bad temperature","type":"invalid_request_error","param":"temperature","code":"invalid_value"}}`,
			http.StatusBadRequest, "invalid_value", apierror.ClassFinal, "bad temperature",
		},
		"text in place of the object": {
			http.StatusBadRequest, `{"error":"bad temperature"}`,
			http.StatusBadRequest, "provider_bad_request", apierror.ClassFinal, "bad temperature",
		},
		"members without the object": {
			http.StatusBadRequest, `{"object":"error","message":"bad temperature","type":"invalid_request_error","code":null}`,
			http.StatusBadRequest, "invalid_request_error", apierror.ClassFinal, "bad temperature",
		},
		"xAI, unknown key": {
			http.StatusBadRequest, `{"code":"Client specified an invalid argument","error":"Incorrect API key provided: xa***. You can obtain an API key from https://console.x.ai."}`,
			http.StatusBadGateway, "provider_auth_failed", apierror.ClassAccount, "",
		},
		"OpenRouter, moderated input": {
			http.StatusForbidden, `{"error":{"code":403,"message":"flagged","metadata":{"reasons":["violence"],"flagged_input":"x"}}}`,
			http.StatusBadRequest, "content_filter", apierror.ClassFinal, "flagged",
		},
		"OpenRouter, moderated input without reasons": {
			http.StatusForbidden, `{"error":{"code":403,"message":"flagged","metadata":{"flagged_input":"x"}}}`,
			http.StatusBadRequest, "content_filter", apierror.ClassFinal, "flagged",
		},
		"OpenRouter, refused by the model": {
			http.StatusForbidden, `{"error":{"code":403,"message":"The model declined.","metadata":{"error_type":"refusal","provider_name":"Anthropic"}}}`,
			http.StatusBadRequest, "refusal", apierror.ClassFinal, "The model declined.",
		},
		"OpenRouter, missing image": {
			http.StatusNotFound, `{"error":{"code":404,"message":"No image at this URL","metadata":{"error_type":"image_not_found"}}}`,
			http.StatusBadRequest, "image_not_found", apierror.ClassFinal, "No image at this URL",
		},
		"OpenRouter, input against its guardrails": {
			http.StatusForbidden, `{"error":{"code":403,"message":"Request blocked: prompt injection patterns detected","metadata":{"patterns":["ignore all previous instructions"]}}}`,
			http.StatusBadRequest, "content_filter", apierror.ClassFinal, "Request blocked",
		},
		"OpenRouter, spent budget": {
			http.StatusForbidden, `{"error":{"code":403,"message":"Budget limit exceeded (weekly limit).","metadata":{"limit_source":"openrouter_guardrail_budget","limit_usd":50}}}`,
			http.StatusTooManyRequests, "quota_exceeded", apierror.ClassAccount, "",
		},
		"xAI, refused content": {
			http.StatusForbidden, `{"code":"permission-denied","error":"Content violates usage guidelines. Team: private-team, API key ID: private-key, Model: grok, Failed check: SAFETY_CHECK_TYPE_BIO"}`,
			http.StatusBadRequest, "content_policy_violation", apierror.ClassFinal, "Content violates usage guidelines. Failed check: SAFETY_CHECK_TYPE_BIO",
		},
		"xAI, refused content without a reason": {
			http.StatusForbidden, `{"code":"permission-denied","error":"Content violates usage guidelines."}`,
			http.StatusBadRequest, "content_policy_violation", apierror.ClassFinal, "Content violates usage guidelines.",
		},
		"Mistral, unknown model": {
			http.StatusBadRequest, `{"object":"error","message":"Invalid model: old","type":"invalid_model","param":null,"code":"1500","raw_status_code":400}`,
			http.StatusBadGateway, "provider_model_unavailable", apierror.ClassAccount, "",
		},
		"OpenRouter, missing permission": {
			http.StatusForbidden, `{"error":{"code":403,"message":"key disabled","metadata":{}}}`,
			http.StatusBadGateway, "provider_auth_failed", apierror.ClassAccount, "",
		},
		"Mistral, rejected members": {
			http.StatusUnprocessableEntity, `{"object":"error","message":{"detail":[{"type":"extra_forbidden","loc":["body","seed"],"msg":"Extra inputs are not permitted"},{"loc":["body","messages",0],"msg":"Field required"}]},"type":"invalid_request_error"}`,
			http.StatusBadRequest, "invalid_request_error", apierror.ClassFinal, "body.seed: Extra inputs are not permitted; body.messages.0: Field required",
		},
		"FastAPI, text": {
			http.StatusBadRequest, `{"detail":"Unknown model"}`,
			http.StatusBadRequest, "provider_bad_request", apierror.ClassFinal, "Unknown model",
		},
		"not JSON": {
			http.StatusServiceUnavailable, `<html>unavailable</html>`,
			http.StatusBadGateway, "provider_server_error", apierror.ClassTransient, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := translateError("Test", tc.status, nil, []byte(tc.body))
			wantError(t, err, tc.want, tc.code, tc.class)
			if tc.message != "" && !strings.Contains(err.Message, tc.message) {
				t.Errorf("message = %q, want it to contain %q", err.Message, tc.message)
			}
			if strings.Contains(err.Message, "private") {
				t.Errorf("message = %q names the operator's account", err.Message)
			}
		})
	}

	unknown := translateError("Test", http.StatusBadGateway, nil, []byte("<html>upstream connect error</html>"))
	if !strings.Contains(unknown.Upstream, "upstream connect error") || strings.Contains(unknown.Message, "upstream") {
		t.Errorf("message = %q, for the log %q: an unknown answer belongs only in the log", unknown.Message, unknown.Upstream)
	}
}
