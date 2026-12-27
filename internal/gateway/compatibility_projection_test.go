package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCompatibilityEndpointsFailClosedBeforeProviderDispatch(t *testing.T) {
	var providerCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		providerCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()

	engine := newGateway(t, Dependencies{Config: testConfigWithOpenAIBaseURL(t, upstream.URL)})
	tests := []struct {
		name string
		path string
		body string
		want string
	}{
		{
			name: "chat unknown generation field",
			path: "/v1/chat/completions",
			body: `{"model":"default-chat","messages":[{"role":"user","content":"hello"}],"seed":42}`,
			want: `"path":"request.seed"`,
		},
		{
			name: "responses unsupported continuation",
			path: "/v1/responses",
			body: `{"model":"default-chat","input":"hello","previous_response_id":"resp_1"}`,
			want: `"path":"request.previous_response_id"`,
		},
		{
			name: "messages nested cache control",
			path: "/v1/messages",
			body: `{"model":"default-chat","max_tokens":32,"messages":[{"role":"user","content":[{"type":"text","text":"hello","cache_control":{"type":"ephemeral"}}]}]}`,
			want: `"path":"request.messages[0].content[0].cache_control"`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			before := providerCalls.Load()
			request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			if response.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
			}
			body := response.Body.String()
			for _, fragment := range []string{
				`"code":"compatibility_projection_not_supported"`,
				`"translation_plan"`,
				`"target":"polaris.interactions.v1"`,
				test.want,
			} {
				if !strings.Contains(body, fragment) {
					t.Fatalf("body does not contain %s: %s", fragment, body)
				}
			}
			if providerCalls.Load() != before {
				t.Fatal("provider was called for a rejected projection")
			}
		})
	}
}

func TestMessagesRequiresPositiveMaxTokens(t *testing.T) {
	engine := newGateway(t, Dependencies{Config: testConfigWithOpenAIBaseURL(t, "http://unused.invalid")})
	for _, test := range []struct {
		name string
		body string
		code string
	}{
		{name: "missing", body: `{"model":"default-chat","messages":[{"role":"user","content":"hello"}]}`, code: "missing_max_tokens"},
		{name: "zero", body: `{"model":"default-chat","max_tokens":0,"messages":[{"role":"user","content":"hello"}]}`, code: "invalid_max_tokens"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
			}
		})
	}
}
