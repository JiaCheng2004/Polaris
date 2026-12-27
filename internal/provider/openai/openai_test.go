package openai

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
)

// recorded is one request as the fake provider received it.
type recorded struct {
	method, path, authorization, contentType string
	body                                     []byte
}

// newRecordingClient returns a client whose provider records each request before
// handler answers it.
func newRecordingClient(t *testing.T, handler http.HandlerFunc) (*Client, *recorded) {
	t.Helper()
	request := &recorded{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*request = recorded{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), body}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return NewClient(config.ProviderConfig{APIKey: "sk-test", BaseURL: server.URL + "/v1", Timeout: 5 * time.Second}), request
}

func reply(status int, contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func wantCode(t *testing.T, err error, status int, code string) {
	t.Helper()
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != status || apiErr.Code != code {
		t.Fatalf("error = %#v, want %d %s", err, status, code)
	}
}

// A redirect could carry the provider credential to another host, so no request
// follows one.
func TestAuthenticatedRequestsDoNotFollowRedirects(t *testing.T) {
	t.Parallel()

	reached := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer target.Close()
	client, _ := newRecordingClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL)
		w.WriteHeader(http.StatusFound)
	})

	_, err := NewVoiceAdapter(client, "openai/speech-model").TextToSpeech(t.Context(), speechOf("hello"))
	wantCode(t, err, http.StatusBadGateway, "provider_redirect_rejected")
	if reached {
		t.Fatal("the redirect was followed")
	}
}
