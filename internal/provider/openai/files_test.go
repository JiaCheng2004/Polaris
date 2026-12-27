package openai

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func newFiles(t *testing.T, handler http.HandlerFunc) *FilesAdapter {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewFilesAdapter(NewClient(config.ProviderConfig{
		APIKey: "sk-test", BaseURL: server.URL + "/v1", Timeout: 5 * time.Second, Retry: config.RetryConfig{MaxAttempts: 1},
	}))
}

func upload(ctx context.Context, adapter *FilesAdapter, purpose modality.FilePurpose) (*modality.ProviderFileHandle, error) {
	return adapter.Materialize(ctx, &modality.FileMaterializeRequest{
		MimeType: "application/pdf", Filename: "report.pdf", Purpose: purpose, Body: strings.NewReader("%PDF bytes"), Size: 10,
	})
}

func TestUploadOfAFile(t *testing.T) {
	expires := time.Now().Add(time.Hour).Truncate(time.Second).UTC()
	adapter := newFiles(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/files" || r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("request = %s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		if r.ContentLength <= 10 {
			t.Errorf("Content-Length = %d, want the file and the form around it", r.ContentLength)
		}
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
		if r.FormValue("purpose") != "vision" || string(content) != "%PDF bytes" || header.Filename != "report.pdf" || header.Header.Get("Content-Type") != "application/pdf" {
			t.Errorf("purpose %q, content %q, header %+v", r.FormValue("purpose"), content, header)
		}
		_, _ = fmt.Fprintf(w, `{"id":"file_1","object":"file","bytes":10,"filename":"report.pdf","purpose":"vision","created_at":1714857600,"expires_at":%d}`, expires.Unix())
	})
	handle, err := upload(t.Context(), adapter, modality.FilePurposeVision)
	if err != nil || handle.ProviderFileID != "file_1" || handle.ExpiresAt == nil || !handle.ExpiresAt.Equal(expires) {
		t.Fatalf("Materialize() = %+v, %v", handle, err)
	}
	if _, err := upload(t.Context(), adapter, "batch"); err == nil || !strings.Contains(err.Error(), "purpose") {
		t.Fatalf("an unknown purpose: error = %v", err)
	}
}

func TestInvalidAnswersToAnUpload(t *testing.T) {
	for body, wantID := range map[string]string{
		`{"object":"file","bytes":10}`:         "",
		`{"id":"file_1","expires_at":"never"}`: "file_1", // it has to be deleted
	} {
		ctx, gate := executiontest.Record(t.Context())
		handle, err := upload(ctx, newFiles(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, body)
		}), modality.FilePurposeUserData)
		if err == nil || (handle == nil) != (wantID == "") || handle != nil && handle.ProviderFileID != wantID {
			t.Errorf("%s: Materialize() = %+v, %v", body, handle, err)
		}
		if outcome := gate.Only(t); outcome.Err == nil || outcome.Status != http.StatusOK || outcome.Local {
			t.Errorf("%s: outcome = %+v", body, outcome)
		}
	}
}

func TestDeletionOfAFile(t *testing.T) {
	for _, test := range []struct {
		status  int
		body    string
		deleted bool
	}{
		{http.StatusOK, `{"id":"file_1","object":"file","deleted":true}`, true},
		{http.StatusOK, `{"id":"file_1","object":"file","deleted":false}`, false},
		{http.StatusNotFound, `{"error":{"message":"missing","code":"not_found"}}`, true},
		{http.StatusGone, `{"error":{"message":"missing"}}`, true},
		{http.StatusInternalServerError, `{"error":{"message":"broken"}}`, false},
	} {
		adapter := newFiles(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodDelete || r.URL.Path != "/v1/files/file_1" {
				t.Errorf("request = %s %s", r.Method, r.URL.Path)
			}
			w.WriteHeader(test.status)
			_, _ = io.WriteString(w, test.body)
		})
		if err := adapter.Delete(t.Context(), "file_1"); (err == nil) != test.deleted {
			t.Errorf("status %d, %s: Delete() error = %v", test.status, test.body, err)
		}
	}
	if err := NewFilesAdapter(nil).Delete(t.Context(), " "); err == nil {
		t.Error("a deletion without an ID succeeded")
	}
}
