package anthropic

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func newFiles(t *testing.T, handler http.HandlerFunc) *FilesAdapter {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("anthropic-beta"); got != filesBeta {
			t.Errorf("anthropic-beta = %q", got)
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return NewFilesAdapter(NewClient(config.ProviderConfig{
		APIKey: "sk-anthropic", BaseURL: server.URL, Timeout: 5 * time.Second, Retry: config.RetryConfig{MaxAttempts: 1},
	}))
}

func TestUploadOfAFile(t *testing.T) {
	for body, want := range map[string]struct {
		id string
		ok bool
	}{
		`{"id":"file_1","type":"file","size_bytes":8,"mime_type":"application/pdf","created_at":"2026-05-06T00:00:00Z"}`: {"file_1", true},
		`{"id":"file_1","mime_type":8}`: {"file_1", false}, // it has to be deleted
		`{"type":"file"}`:               {"", false},
	} {
		handle, err := newFiles(t, func(w http.ResponseWriter, r *http.Request) {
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
			if r.Method != http.MethodPost || r.URL.Path != "/v1/files" || string(content) != "%PDF-1.4" || len(r.MultipartForm.Value) != 0 ||
				header.Filename != "eval.pdf" || header.Header.Get("Content-Type") != "application/pdf" {
				t.Errorf("%s %s: content %q, header %+v, fields %v", r.Method, r.URL.Path, content, header, r.MultipartForm.Value)
			}
			_, _ = io.WriteString(w, body)
		}).Materialize(t.Context(), &modality.FileMaterializeRequest{
			MimeType: "application/pdf", Filename: "eval.pdf", Purpose: modality.FilePurposeUserData, Body: strings.NewReader("%PDF-1.4"), Size: 8,
		})
		if (err == nil) != want.ok || (handle == nil) != (want.id == "") || handle != nil && handle.ProviderFileID != want.id {
			t.Errorf("%s: Materialize() = %+v, %v", body, handle, err)
		}
		if want.ok && handle.MimeType != "application/pdf" {
			t.Errorf("media type = %q", handle.MimeType)
		}
	}
}

func TestDeletionOfAFile(t *testing.T) {
	for status, deleted := range map[int]bool{
		http.StatusOK: true, http.StatusNotFound: true, http.StatusGone: true, http.StatusInternalServerError: false,
	} {
		adapter := newFiles(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodDelete || r.URL.Path != "/v1/files/file_1" {
				t.Errorf("request = %s %s", r.Method, r.URL.Path)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{}`)
		})
		if err := adapter.Delete(t.Context(), "file_1"); (err == nil) != deleted {
			t.Errorf("status %d: Delete() error = %v", status, err)
		}
	}
	if err := NewFilesAdapter(nil).Delete(t.Context(), " "); err == nil {
		t.Error("a deletion without an ID succeeded")
	}
}
