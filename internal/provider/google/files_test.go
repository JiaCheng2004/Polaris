package google

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// fileAPI stands in for the Files API. A file is in processing for the first
// looks at it, and then has the final state.
type fileAPI struct {
	*FilesAdapter
	requests []string
	content  []byte
	looks    int
	final    string
	status   int // of the answer to the upload
}

func newFileAPI(t *testing.T, looks int, final string) *fileAPI {
	t.Helper()
	api := &fileAPI{looks: looks, final: final, status: http.StatusOK}
	server := httptest.NewUnstartedServer(nil)
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.requests = append(api.requests, r.Method+" "+r.URL.Path)
		state := "PROCESSING"
		if api.looks <= 0 {
			state = api.final
		}
		switch {
		case r.URL.Path == "/upload/v1beta/files":
			if got := r.Header.Get("X-Goog-Upload-Header-Content-Length"); got != strconv.Itoa(len(api.content)) {
				t.Errorf("announced length = %q", got)
			}
			w.Header().Set("X-Goog-Upload-URL", server.URL+"/session")
		case r.URL.Path == "/session":
			if r.Header.Get("x-goog-api-key") != "" {
				t.Error("the upload URL received the API key")
			}
			if offset, command := r.Header.Get("X-Goog-Upload-Offset"), r.Header.Get("X-Goog-Upload-Command"); offset != "0" || command != "upload, finalize" {
				t.Errorf("offset = %q, command = %q", offset, command)
			}
			content, _ := io.ReadAll(r.Body)
			if !bytes.Equal(content, api.content) || r.ContentLength != int64(len(api.content)) {
				t.Errorf("received %d bytes, announced %d", len(content), r.ContentLength)
			}
			w.WriteHeader(api.status)
			_, _ = io.WriteString(w, `{"file":{"name":"files/abc","uri":"https://files.example/v1beta/files/abc","mimeType":"video/mp4","sizeBytes":"1","createTime":"2026-12-01T00:00:00Z","expirationTime":"2026-12-03T00:00:00Z","state":"`+state+`"}}`)
		case r.Method == http.MethodGet:
			api.looks--
			_, _ = io.WriteString(w, `{"name":"files/abc","state":"`+state+`"}`)
		}
	})
	server.Start()
	t.Cleanup(server.Close)
	api.FilesAdapter = NewFilesAdapter(NewClient(config.ProviderConfig{APIKey: "key", BaseURL: server.URL}))
	api.pollInterval = time.Millisecond
	return api
}

func (a *fileAPI) upload(ctx context.Context, content []byte) (*modality.ProviderFileHandle, error) {
	a.content = content
	return a.Materialize(ctx, &modality.FileMaterializeRequest{
		Body: bytes.NewReader(content), Size: int64(len(content)), Filename: "clip.mp4", MimeType: "video/mp4", Purpose: modality.FilePurposeUserData,
	})
}

func TestUploadWaitsUntilTheFileIsReady(t *testing.T) {
	api := newFileAPI(t, 2, "ACTIVE")
	content := bytes.Repeat([]byte("google-stream"), 64<<10)
	handle, err := api.upload(t.Context(), content)
	if err != nil {
		t.Fatal(err)
	}
	if handle.ProviderFileID != "https://files.example/v1beta/files/abc" || handle.MimeType != "video/mp4" ||
		handle.ExpiresAt == nil || !handle.ExpiresAt.Equal(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("handle = %+v", handle)
	}
	if want := []string{"POST /upload/v1beta/files", "POST /session", "GET /v1beta/files/abc", "GET /v1beta/files/abc", "GET /v1beta/files/abc"}; !slices.Equal(api.requests, want) {
		t.Errorf("requests = %q", api.requests)
	}
}

// The caller needs the ID of such a file to delete it.
func TestFilesThatGoogleCannotUse(t *testing.T) {
	handle, err := newFileAPI(t, 1, "FAILED").upload(t.Context(), []byte("x"))
	if codeOf(err) != "file_processing_failed" || handle == nil || resourceName(handle.ProviderFileID) != "files/abc" {
		t.Errorf("failed processing: %+v, %v", handle, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	handle, err = newFileAPI(t, 1<<30, "").upload(ctx, []byte("x"))
	if codeOf(err) != "provider_timeout" || handle == nil {
		t.Errorf("endless processing: %+v, %v", handle, err)
	}
}

func TestUploadReportsTheFailureOfItsSource(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Goog-Upload-URL", "http://"+r.Host+"/session")
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer server.Close()
	broken := errors.New("source failed")
	_, err := NewFilesAdapter(NewClient(config.ProviderConfig{BaseURL: server.URL})).Materialize(t.Context(), &modality.FileMaterializeRequest{
		Body: io.MultiReader(strings.NewReader("ab"), iotest.ErrReader(broken)), Size: 4,
	})
	if !errors.Is(err, broken) {
		t.Errorf("error = %v, want the failure of the source", err)
	}
}

func TestUploadFailures(t *testing.T) {
	api := newFileAPI(t, 0, "ACTIVE")
	api.status = http.StatusServiceUnavailable
	if _, err := api.upload(t.Context(), []byte("x")); codeOf(err) != "provider_server_error" {
		t.Errorf("error = %v", err)
	}
	for want, req := range map[string]*modality.FileMaterializeRequest{
		"invalid_file_size": {Body: strings.NewReader("x"), Size: -1},
		"file_too_large":    {Body: strings.NewReader("xy"), Size: 2, MaxBytes: 1},
	} {
		if _, err := api.Materialize(t.Context(), req); codeOf(err) != want {
			t.Errorf("error = %v, want code %s", err, want)
		}
	}
	adapter := NewFilesAdapter(newAPI(t, http.StatusOK, `{}`).Client)
	if _, err := adapter.Materialize(t.Context(), &modality.FileMaterializeRequest{Body: strings.NewReader("x"), Size: 1}); codeOf(err) != "provider_invalid_response" {
		t.Errorf("without an upload URL: %v", err)
	}
}

func TestDeleteFile(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusOK: "", http.StatusNotFound: "", http.StatusGone: "", http.StatusForbidden: "provider_auth_failed",
	} {
		server := newAPI(t, status, `{}`)
		adapter := NewFilesAdapter(server.Client)
		for _, id := range []string{"files/abc", "https://files.example/v1beta/files/abc"} {
			if err := adapter.Delete(t.Context(), id); codeOf(err) != want {
				t.Errorf("status %d: %v", status, err)
			}
			if server.path != "/v1beta/files/abc" {
				t.Errorf("path = %q", server.path)
			}
		}
	}
	if err := NewFilesAdapter(NewClient(config.ProviderConfig{})).Delete(t.Context(), " "); codeOf(err) != "missing_file_id" {
		t.Errorf("no ID: %v", err)
	}
}
