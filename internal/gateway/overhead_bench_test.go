package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// BenchmarkGatewayOverhead measures what the gateway adds to a request.
// ErrorPath names an unknown model, so that no provider is asked. ChatCompletion
// includes a call of a provider on the same machine. docs/LOAD_TESTING.md says how to
// compare two versions.
func BenchmarkGatewayOverhead(b *testing.B) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-bench","object":"chat.completion","created":1700000000,"model":"gpt-6.2-sol","choices":[{"index":0,"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()

	engine := bareGateway(b, Dependencies{Config: goldenConfig(upstream.URL+"/v1", upstream.URL)})

	cases := []struct {
		name string
		body string
		want int
	}{
		{name: "ErrorPath", body: `{"model":"openai/does-not-exist","messages":[{"role":"user","content":"ping"}]}`, want: http.StatusNotFound},
		{name: "ChatCompletion", body: `{"model":"openai/gpt-6.2-sol","messages":[{"role":"user","content":"ping"}]}`, want: http.StatusOK},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				engine.ServeHTTP(rec, req)
				if rec.Code != tc.want {
					b.Fatalf("status = %d, want %d", rec.Code, tc.want)
				}
			}
		})
	}
}
