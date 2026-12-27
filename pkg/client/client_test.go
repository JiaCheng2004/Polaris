package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewRejectsEmptyBaseURL(t *testing.T) {
	if _, err := New(""); err == nil {
		t.Fatalf("expected error for empty baseURL")
	}
}

func TestNewRejectsUnsafeBaseURLs(t *testing.T) {
	t.Parallel()
	for _, baseURL := range []string{
		"ftp://gateway.example.com",
		"https://",
		"https://user:secret@gateway.example.com",
		"https://gateway.example.com?tenant=other",
		"https://gateway.example.com?",
		"https://gateway.example.com/#fragment",
		"https://gateway.example.com/#",
	} {
		t.Run(baseURL, func(t *testing.T) {
			t.Parallel()
			if _, err := New(baseURL); err == nil {
				t.Fatalf("New(%q) succeeded", baseURL)
			}
		})
	}
}

func TestNewAppliesOptions(t *testing.T) {
	httpClient := &http.Client{}

	client, err := New("http://localhost:8080", WithAPIKey("secret"), WithTimeout(2*time.Second), WithHTTPClient(httpClient))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	if client.apiKey != "secret" {
		t.Fatalf("expected api key to be set, got %q", client.apiKey)
	}
	if client.httpClient == httpClient {
		t.Fatalf("client retained caller-owned httpClient pointer")
	}
	if httpClient.Timeout != 0 {
		t.Fatalf("caller-owned timeout mutated to %s", httpClient.Timeout)
	}
}

func TestOptionsRejectImpossibleLimits(t *testing.T) {
	limits := map[string]func(int64) Option{
		"response": WithMaxResponseBytes, "JSON": WithMaxJSONResponseBytes, "timeout": func(limit int64) Option { return WithTimeout(time.Duration(limit)) },
	}
	for name, option := range limits {
		for limit, valid := range map[int64]bool{-1: false, 0: false, 1: true, math.MaxInt64 - 1: true, math.MaxInt64: name == "timeout"} {
			if _, err := New("http://localhost:8080", option(limit)); (err == nil) != valid {
				t.Errorf("%s of %d: %v", name, limit, err)
			}
		}
	}
}

// The API key goes only to addresses of the gateway.
func TestGatewayOrigin(t *testing.T) {
	for base, targets := range map[string]map[string]bool{
		"https://gateway.example/polaris": {
			"https://gateway.example/x": true, "https://GATEWAY.example:443/x": true, "wss://gateway.example/x": true,
			"http://gateway.example/x": false, "ws://gateway.example/x": false, "https://gateway.example:8443/x": false, "https://gateway.example.evil/x": false,
			"https://sub.gateway.example/x": false, "https://user@gateway.example/x": false, "ftp://gateway.example/x": false, "//gateway.example/x": false,
		},
		"http://127.0.0.1:8080":  {"http://127.0.0.1:8080/x": true, "ws://127.0.0.1:8080/x": true, "http://127.0.0.1/x": false, "http://localhost:8080/x": false},
		"http://gateway.example": {"http://gateway.example:80/x": true, "http://gateway.example:443/x": false},
	} {
		client := newTestClient(t, base)
		for raw, want := range targets {
			target, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			if got := client.sameGatewayOrigin(target); got != want {
				t.Errorf("%s belongs to %s: %t", raw, base, got)
			}
		}
	}
}

func TestLoggedClientHidesItsKey(t *testing.T) {
	client := newTestClient(t, "https://gateway.test/polaris", WithAPIKey("plr_test_secret"))
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		for _, value := range []any{client, *client} {
			if text := fmt.Sprintf(verb, value); strings.Contains(text, "secret") || !strings.Contains(text, "gateway.test") {
				t.Errorf("%s = %s", verb, text)
			}
		}
	}
}

func TestTimeoutOptions(t *testing.T) {
	supplied := WithHTTPClient(&http.Client{Timeout: time.Hour})
	for name, test := range map[string]struct {
		options []Option
		want    time.Duration
	}{
		"default":                        {nil, time.Minute},
		"client without a timeout":       {[]Option{WithHTTPClient(&http.Client{})}, time.Minute},
		"client with a timeout":          {[]Option{supplied}, time.Hour},
		"option before a client":         {[]Option{WithTimeout(time.Second), supplied}, time.Second},
		"option after a client":          {[]Option{supplied, WithTimeout(time.Second)}, time.Second},
		"client with a negative timeout": {[]Option{WithHTTPClient(&http.Client{Timeout: -1})}, time.Minute},
	} {
		client := newTestClient(t, "http://localhost:8080", test.options...)
		if client.timeout != test.want || client.httpClient.Timeout != test.want || client.streamClient.Timeout != 0 {
			t.Errorf("%s: timeout = %s, unary = %s, stream = %s", name, client.timeout, client.httpClient.Timeout, client.streamClient.Timeout)
		}
	}
}

func TestCustomHTTPClientCannotEnableRedirectsOrForwardCredentials(t *testing.T) {
	t.Parallel()
	var destinationCalls atomic.Int64
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		destinationCalls.Add(1)
	}))
	defer destination.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", destination.URL)
		w.WriteHeader(http.StatusFound)
	}))
	defer redirector.Close()

	var policyCalls atomic.Int64
	callerClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			policyCalls.Add(1)
			return nil
		},
	}
	client, err := New(redirector.URL, WithAPIKey("secret"), WithHTTPClient(callerClient))
	if err != nil {
		t.Fatal(err)
	}
	err = client.doJSON(context.Background(), http.MethodGet, "/redirect", nil, nil, &ModelList{})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusFound {
		t.Fatalf("redirect error = %#v", err)
	}
	if destinationCalls.Load() != 0 || policyCalls.Load() != 0 {
		t.Fatalf("redirect followed: destination=%d caller-policy=%d", destinationCalls.Load(), policyCalls.Load())
	}
	if callerClient.CheckRedirect == nil {
		t.Fatal("caller-owned redirect policy was mutated")
	}
}

func TestDoJSONRequiresJSONContentTypeAndBoundsBody(t *testing.T) {
	t.Parallel()
	t.Run("content type", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, `{"object":"list","data":[]}`)
		}))
		defer server.Close()
		client := newTestClient(t, server.URL)
		err := client.doJSON(context.Background(), http.MethodGet, "/v1/models", nil, nil, &ModelList{})
		if err == nil || !strings.Contains(err.Error(), "Content-Type") {
			t.Fatalf("wrong Content-Type error = %v", err)
		}
	})

	t.Run("body limit", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"list","data":[],"padding":"`+strings.Repeat("x", 128)+`"}`)
		}))
		defer server.Close()
		client := newTestClient(t, server.URL, WithMaxJSONResponseBytes(64))
		err := client.doJSON(context.Background(), http.MethodGet, "/v1/models", nil, nil, &ModelList{})
		if err == nil || !strings.Contains(err.Error(), "exceeds 64 bytes") {
			t.Fatalf("oversized JSON error = %v", err)
		}
	})

	t.Run("no content", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()
		client := newTestClient(t, server.URL)
		if err := client.doJSON(context.Background(), http.MethodDelete, "/v1/files/id", nil, nil, nil); err != nil {
			t.Fatalf("empty success response = %v", err)
		}
	})
}

func TestBinaryResponseIsBounded(t *testing.T) {
	t.Parallel()
	for size, accepted := range map[int]bool{64: true, 65: false} {
		server := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush() // hides the length
			_, _ = io.WriteString(w, strings.Repeat("x", size))
		})
		client := newTestClient(t, server.URL, WithMaxResponseBytes(64))
		_, err := client.CreateSpeech(context.Background(), &SpeechRequest{})
		if accepted != (err == nil) || !accepted && !strings.Contains(err.Error(), "exceeds 64 bytes") {
			t.Errorf("%d bytes: error = %v", size, err)
		}
	}
}

func TestDoJSONDecodesAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"blocked","type":"permission_error","code":"model_not_allowed","param":"model"}}`))
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, WithAPIKey("secret"))
	err := client.doJSON(context.Background(), http.MethodGet, "/v1/models", nil, nil, &ModelList{})
	if err == nil {
		t.Fatalf("expected error")
	}

	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected APIError, got %T", err)
	}
	if apiErr.StatusCode != http.StatusForbidden || apiErr.Code != "model_not_allowed" {
		t.Fatalf("unexpected API error %#v", apiErr)
	}
}
