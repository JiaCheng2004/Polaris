package openaicompat

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewClient(Profile{Slug: "test", Name: "Test", BaseURL: "http://unused.invalid"}, config.ProviderConfig{
		APIKey:  "sk-test",
		BaseURL: server.URL,
		Timeout: 5 * time.Second,
	})
}

// reply answers every request with body.
func reply(contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(body))
	}
}

func userMessage(text string) *modality.ChatRequest {
	return &modality.ChatRequest{
		Model:    "test/test-model",
		Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewTextContent(text)}},
	}
}

func wantError(t *testing.T, err error, status int, code string, class apierror.Class) {
	t.Helper()
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %v, want an API error", err)
	}
	if apiErr.Status != status || apiErr.Code != code || apiErr.Class() != class {
		t.Fatalf("got %d %s (%v): %s, want %d %s (%v)", apiErr.Status, apiErr.Code, apiErr.Class(), apiErr.Message, status, code, class)
	}
}
