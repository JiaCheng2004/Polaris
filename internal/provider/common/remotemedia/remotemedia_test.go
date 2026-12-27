package remotemedia

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const png = "\x89PNG\r\n\x1a\n"

func TestFetch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/typed":
			w.Header().Set("Content-Type", "Image/WebP; quality=1")
			_, _ = w.Write([]byte("content"))
		case "/untyped":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte(png))
		case "/large":
			_, _ = w.Write([]byte(strings.Repeat("x", 17)))
		case "/cut":
			w.Header().Set("Content-Length", "16")
			_, _ = w.Write([]byte("x"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	for path, want := range map[string]struct{ mediaType, content, code string }{
		"/typed":   {mediaType: "image/webp", content: "content"},
		"/untyped": {mediaType: "image/png", content: png},
		"/large":   {code: "media_too_large"},
		"/cut":     {code: "media_unavailable"},
		"/missing": {code: "media_unavailable"},
	} {
		mediaType, content, err := Fetch(context.Background(), server.Client(), server.URL+path, "image", 16)
		if want.code != "" {
			assertError(t, path, err, http.StatusBadRequest, want.code, "image")
			continue
		}
		if err != nil || mediaType != want.mediaType || string(content) != want.content {
			t.Errorf("%s: Fetch() = %q, %q, %v", path, mediaType, content, err)
		}
	}
}

func TestLoadImage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(png))
	}))
	defer server.Close()

	for reference, want := range map[string]struct{ mediaType, encoded, code string }{
		server.URL:                                           {mediaType: "image/png", encoded: "iVBORw0KGgo="},
		"data:image/jpeg;base64,Zm9v":                        {mediaType: "image/jpeg", encoded: "Zm9v"},
		"DATA:;base64,iVBORw0KGgo":                           {mediaType: "image/png", encoded: "iVBORw0KGgo="},
		"data:,plain":                                        {mediaType: "text/plain", encoded: "cGxhaW4="},
		"data:image/png;base64,AAAAAAAAAAAAAA==":             {mediaType: "image/png", encoded: "AAAAAAAAAAAAAA=="},
		"data:image/png;base64,***":                          {code: "invalid_image_data_uri"},
		"data:image/png;base64," + strings.Repeat("AAAA", 5): {code: "media_too_large"},
		server.URL + "/%zz":                                  {code: "media_unavailable"},
	} {
		mediaType, encoded, err := LoadImage(context.Background(), server.Client(), reference, "image", 10)
		if want.code != "" {
			assertError(t, reference, err, http.StatusBadRequest, want.code, "image")
			continue
		}
		if err != nil || mediaType != want.mediaType || encoded != want.encoded {
			t.Errorf("%s: LoadImage() = %q, %q, %v", reference, mediaType, encoded, err)
		}
	}
}

// A small request can name many large images, which would all be in memory together.
func TestImagesOfOneRequest(t *testing.T) {
	const each = 12 << 20
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size, _ := strconv.Atoi(r.URL.Query().Get("size"))
		_, _ = w.Write(append([]byte(png), make([]byte, size-len(png))...))
	}))
	defer server.Close()
	address := func(size int64) string { return fmt.Sprintf("%s?size=%d", server.URL, size) }

	images := NewImages(server.Client(), each)
	load := func(reference string) error {
		_, _, err := images.Load(context.Background(), reference, "image")
		return err
	}
	assertError(t, "one too large", load(address(each+1)), http.StatusBadRequest, "media_too_large", "image")
	for range 2 {
		if err := load(address(each)); err != nil {
			t.Fatal(err)
		}
	}
	err := load(address(each))
	assertError(t, "too large together", err, http.StatusBadRequest, "media_too_large", "image")
	if !strings.Contains(err.Error(), "32 MiB together") {
		t.Errorf("error = %v", err)
	}
	if err := load(address(maxTotalBytes - 2*each)); err != nil {
		t.Errorf("the images fit exactly: %v", err)
	}
	assertError(t, "one more", load("data:image/png;base64,AAAA"), http.StatusBadRequest, "media_too_large", "image")
}

func TestScheme(t *testing.T) {
	for reference, want := range map[string]string{
		"": "", "HTTPS://example.com": "https", "gs://bucket": "gs", "data:,a": "data",
		"iVBORw0KGgo=": "", "/9j/4AAQ:": "",
	} {
		if got := Scheme(reference); got != want {
			t.Errorf("Scheme(%q) = %q", reference, got)
		}
	}
}

func TestFetchErrorsTellWhoIsAtFault(t *testing.T) {
	policy := transport.NewSSRFClient(config.FileSSRFConfig{}, time.Second, nil)
	for name, rawURL := range map[string]string{
		"private address": "https://127.0.0.1/image.png",
		"scheme":          "http://example.com/image.png",
	} {
		_, _, err := Fetch(context.Background(), policy, rawURL, "image", 16)
		assertError(t, name, err, http.StatusBadRequest, "media_url_not_allowed", "image")
	}
	_, _, err := Fetch(context.Background(), policy, "https://bad host/", "image", 16)
	assertError(t, "malformed URL", err, http.StatusBadRequest, "media_unavailable", "image")

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	_, _, err = Fetch(context.Background(), http.DefaultClient, closed.URL, "image", 16)
	assertError(t, "unreachable server", err, http.StatusBadRequest, "media_unavailable", "image")

	// The caller's own deadline says nothing about the URL.
	expired, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	_, _, err = Fetch(expired, http.DefaultClient, closed.URL, "image", 16)
	assertError(t, "expired request", err, http.StatusGatewayTimeout, "provider_timeout", "")
}

func assertError(t *testing.T, name string, err error, status int, code, param string) {
	t.Helper()
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != status || apiErr.Code != code || apiErr.Param != param {
		t.Errorf("%s: error = %#v, want %d %s for %q", name, err, status, code, param)
	}
}
