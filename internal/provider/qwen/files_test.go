package qwen

import (
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestQwenFilesUploadUsesConfiguredFilesAuthorityAndMultipartPurpose(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/compatible-mode/v1/files" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.RequestURI())
		}
		if got := r.Header.Get("Authorization"); got != "Bearer qwen-files-key" {
			t.Fatalf("Authorization = %q", got)
		}
		mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "multipart/form-data" {
			t.Fatalf("Content-Type = %q, err = %v", r.Header.Get("Content-Type"), err)
		}
		reader := multipart.NewReader(r.Body, params["boundary"])
		fields := map[string]string{}
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("read multipart: %v", err)
			}
			data, err := io.ReadAll(part)
			if err != nil {
				t.Fatalf("read part: %v", err)
			}
			fields[part.FormName()] = string(data)
			if part.FormName() == "file" && part.FileName() != "report.pdf" {
				t.Fatalf("file name = %q", part.FileName())
			}
		}
		if fields["purpose"] != "file-extract" || fields["file"] != "%PDF test" {
			t.Fatalf("multipart fields = %#v", fields)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"file-fe-123","object":"file","bytes":9,"filename":"report.pdf","purpose":"file-extract","status":"processed","created_at":1715935833}`))
	}))
	defer server.Close()

	client := NewClient(config.ProviderConfig{
		APIKey: "qwen-files-key", BaseURL: "https://chat-authority.invalid/compatible-mode/v1",
		Timeout: time.Second, Retry: config.RetryConfig{MaxAttempts: 1},
	})
	adapter := NewFilesAdapter(client, server.URL+"/compatible-mode/v1")
	handle, err := adapter.Materialize(context.Background(), &modality.FileMaterializeRequest{
		Body: strings.NewReader("%PDF test"), Filename: "report.pdf",
		MimeType: "application/pdf", Purpose: modality.FilePurposeUserData,
	})
	if err != nil {
		t.Fatalf("Materialize() error = %v", err)
	}
	if handle.ProviderFileID != "file-fe-123" || handle.MimeType != "application/pdf" {
		t.Fatalf("handle = %#v", handle)
	}
}

func TestQwenFilesRejectsOversizedDocumentBeforeDispatch(t *testing.T) {
	adapter := &FilesAdapter{}
	_, err := adapter.Materialize(context.Background(), &modality.FileMaterializeRequest{
		Body: strings.NewReader("not read"), Size: maxFileExtractBytes + 1,
		MimeType: "application/pdf", Purpose: modality.FilePurposeUserData,
	})
	apiErr, ok := err.(*apierror.APIError)
	if !ok || apiErr.Status != http.StatusRequestEntityTooLarge || apiErr.Code != "file_too_large" {
		t.Fatalf("Materialize() error = %v", err)
	}
}

func TestQwenFilesDeletesUploadThatIsNotProcessed(t *testing.T) {
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			_, _ = w.Write([]byte(`{"id":"file-fe-pending","object":"file","bytes":4,"filename":"file.txt","purpose":"file-extract","status":"processing"}`))
		case http.MethodDelete:
			_, _ = w.Write([]byte(`{"id":"file-fe-pending","object":"file","deleted":true}`))
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()

	adapter := NewFilesAdapter(NewClient(config.ProviderConfig{
		APIKey: "qwen-files-key", Timeout: time.Second,
		Retry: config.RetryConfig{MaxAttempts: 1},
	}), server.URL+"/compatible-mode/v1")
	_, err := adapter.Materialize(context.Background(), &modality.FileMaterializeRequest{
		Body: strings.NewReader("data"), MimeType: "text/plain",
		Purpose: modality.FilePurposeUserData,
	})
	if err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("Materialize() error = %v", err)
	}
	want := []string{
		"POST /compatible-mode/v1/files",
		"DELETE /compatible-mode/v1/files/file-fe-pending",
	}
	if len(methods) != len(want) || methods[0] != want[0] || methods[1] != want[1] {
		t.Fatalf("requests = %v, want %v", methods, want)
	}
}

func TestQwenFilesDeleteIsIdempotentForMissingArtifacts(t *testing.T) {
	for _, tc := range []struct {
		status  int
		wantErr bool
	}{{http.StatusNotFound, false}, {http.StatusGone, false}, {http.StatusInternalServerError, true}} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodDelete || r.URL.RequestURI() != "/compatible-mode/v1/files/file_deleted" {
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.RequestURI())
				}
				if got := r.Header.Get("Authorization"); got != "Bearer qwen-files-key" {
					t.Fatalf("Authorization = %q", got)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":{"message":"missing","code":"not_found"}}`))
			}))
			defer server.Close()
			adapter := NewFilesAdapter(NewClient(config.ProviderConfig{
				APIKey: "qwen-files-key", BaseURL: "https://chat-authority.invalid/compatible-mode/v1", Timeout: time.Second,
				Retry: config.RetryConfig{MaxAttempts: 1},
			}), server.URL+"/compatible-mode/v1")
			err := adapter.Delete(context.Background(), "file_deleted")
			if (err != nil) != tc.wantErr {
				t.Fatalf("Delete() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
