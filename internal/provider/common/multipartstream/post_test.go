package multipartstream

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

func post(t *testing.T, handler http.HandlerFunc, source io.Reader, size int64) (answer struct{ ID string }, err error) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	client := transport.New(transport.Options{BaseURL: server.URL, ProviderName: "Acme", ProviderSlug: "acme"})
	body, err := New(t.Context(), []Field{{Name: "purpose", Value: "test"}}, File{Filename: "a.txt", MediaType: "text/plain", Body: source, Size: size})
	if err != nil {
		t.Fatal(err)
	}
	err = Post(t.Context(), client, "/files", body, 0, &answer, func() error {
		if answer.ID == "" {
			return apierror.InvalidResponse("Acme returned no ID.")
		}
		return nil
	})
	return answer, err
}

func TestPost(t *testing.T) {
	answer, err := post(t, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		content, _ := io.ReadAll(file)
		if string(content) != "hello" || header.Filename != "a.txt" || r.FormValue("purpose") != "test" || r.ContentLength <= 5 {
			t.Errorf("received %q as %q for %q in %d bytes", content, header.Filename, r.FormValue("purpose"), r.ContentLength)
		}
		_, _ = io.WriteString(w, `{"id":"file-1"}`)
	}, strings.NewReader("hello"), 5)
	if err != nil || answer.ID != "file-1" {
		t.Errorf("Post() = %+v, %v", answer, err)
	}
}

// Several things can go wrong at once. The caller has to learn the cause.
func TestPostReportsTheCause(t *testing.T) {
	broken := errors.New("source failed")
	readAll := func(status int, answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
		}
	}
	// The body is larger than what the connection buffers, so the provider
	// answers while the upload is still under way.
	const large = 32 << 20
	withoutReading := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Connection", "close")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"id":"file-1"}`)
		}
	}
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		source  io.Reader
		size    int64
		code    string
		cause   error
	}{
		"unreadable source": {
			handler: readAll(http.StatusBadRequest, `{}`), size: 10, cause: broken,
			source: io.MultiReader(strings.NewReader("hello"), iotest.ErrReader(broken)),
		},
		"refused":           {handler: readAll(http.StatusBadGateway, `{}`), source: strings.NewReader("hello"), size: 5, code: "provider_server_error"},
		"useless answer":    {handler: readAll(http.StatusOK, `{}`), source: strings.NewReader("hello"), size: 5, code: "provider_invalid_response"},
		"refused too early": {handler: withoutReading(http.StatusRequestEntityTooLarge), source: bytes.NewReader(make([]byte, large)), size: large, code: "request_too_large"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := post(t, test.handler, test.source, test.size)
			var apiErr *apierror.APIError
			switch {
			case test.cause != nil && !errors.Is(err, test.cause):
				t.Errorf("error = %v, want %v", err, test.cause)
			case test.code != "" && (!errors.As(err, &apiErr) || apiErr.Code != test.code):
				t.Errorf("error = %v, want code %s", err, test.code)
			}
		})
	}
}

func TestBuffer(t *testing.T) {
	body, contentType, err := Buffer([]Field{{Name: "model", Value: "m"}, {Name: "user", Value: " "}},
		File{FieldName: "image[]", Filename: "../a.png", MediaType: "image/png", Body: strings.NewReader("one")},
		File{Filename: "b", MediaType: "image/png", Body: strings.NewReader("two")},
	)
	if err != nil {
		t.Fatal(err)
	}
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(bytes.NewReader(body), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(form.Value) != 1 || form.Value["model"][0] != "m" {
		t.Errorf("fields = %v, want only those with a value", form.Value)
	}
	if len(form.File["image[]"]) != 1 || len(form.File["file"]) != 1 || form.File["image[]"][0].Filename != "a.png" {
		t.Errorf("files = %v", form.File)
	}

	broken := errors.New("source failed")
	if _, _, err := Buffer(nil, File{MediaType: "image/png", Body: iotest.ErrReader(broken)}); !errors.Is(err, broken) {
		t.Errorf("error = %v, want %v", err, broken)
	}
	if _, _, err := Buffer(nil, File{MediaType: "image/png\r\nX: y", Body: strings.NewReader("")}); err == nil {
		t.Error("a media type with a line break was accepted")
	}
}
