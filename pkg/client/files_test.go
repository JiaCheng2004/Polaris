package client

import (
	"bytes"
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestUploadFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/files" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		mediaType := r.Header.Get("Content-Type")
		if !strings.Contains(mediaType, "multipart/form-data") {
			t.Fatalf("expected multipart content type, got %q", mediaType)
		}
		if got := r.Header.Get("Idempotency-Key"); got != "file-attempt-1" {
			t.Fatalf("Idempotency-Key = %q", got)
		}
		reader, err := r.MultipartReader()
		if err != nil {
			t.Fatalf("MultipartReader() error = %v", err)
		}
		fields := map[string]string{}
		files := map[string][]byte{}
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("NextPart() error = %v", err)
			}
			data, err := io.ReadAll(part)
			if err != nil {
				t.Fatalf("read part: %v", err)
			}
			if part.FileName() != "" {
				files[part.FormName()] = data
				continue
			}
			fields[part.FormName()] = string(data)
		}
		if string(files["file"]) != "file-bytes" || fields["purpose"] != "user_data" {
			t.Fatalf("unexpected multipart payload fields=%#v files=%#v", fields, files)
		}
		if !strings.Contains(fields["metadata"], `"case":"sdk"`) {
			t.Fatalf("unexpected metadata field %q", fields["metadata"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"pl_file_test",
			"object":"file",
			"bytes":10,
			"created_at":1744329600,
			"filename":"note.txt",
			"purpose":"user_data",
			"polaris":{"sha256":"sha","mime_type":"text/plain","project_id":"proj","has_inline_bytes":true,"has_blob_backing":false,"content_url":"http://example.test/content"}
		}`))
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, WithAPIKey("secret"))
	resp, err := client.UploadFile(context.Background(), &FileUploadRequest{
		File:           []byte("file-bytes"),
		IdempotencyKey: "file-attempt-1",
		Filename:       "note.txt",
		ContentType:    "text/plain",
		Purpose:        "user_data",
		Metadata:       map[string]string{"case": "sdk"},
	})
	if err != nil {
		t.Fatalf("UploadFile() error = %v", err)
	}
	if resp.ID != "pl_file_test" || resp.Polaris.ContentURL == "" {
		t.Fatalf("unexpected file response %#v", resp)
	}
}

func TestUploadsDescribeTheFile(t *testing.T) {
	var sent map[string]string
	var lock sync.Mutex
	client := newTestClient(t, newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		reader, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return
		}
		parts := map[string]string{}
		for part, err := reader.NextPart(); err == nil; part, err = reader.NextPart() {
			content, _ := io.ReadAll(part)
			parts[part.FormName()] = string(content)
			if part.FileName() != "" {
				parts[part.FormName()] = part.FileName() + " " + part.Header.Get("Content-Type") + " " + string(content)
			}
		}
		lock.Lock()
		sent = parts
		lock.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}).URL)
	check := func(want map[string]string, err error) {
		t.Helper()
		lock.Lock()
		defer lock.Unlock()
		if err != nil || !maps.Equal(sent, want) {
			t.Errorf("sent %q, want %q; %v", sent, want, err)
		}
	}
	metadata := map[string]string{"case": "sdk"}
	complete := map[string]string{
		"file": "note.txt text/markdown file-bytes", "filename": "note.txt", "mime_type": "text/plain", "purpose": "user_data",
		"expires_at": "2099-01-01T00:00:00Z", "metadata": `{"case":"sdk"}`,
	}
	_, err := client.UploadFile(t.Context(), &FileUploadRequest{
		File: []byte("file-bytes"), Filename: "note.txt", ContentType: "text/markdown", MimeType: "text/plain", Purpose: "user_data", ExpiresAt: "2099-01-01T00:00:00Z", Metadata: metadata,
	})
	check(complete, err)
	_, err = client.UploadFileReader(t.Context(), &FileReaderUploadRequest{
		Reader: strings.NewReader("file-bytes"), Size: 10, Filename: "note.txt", ContentType: "text/markdown", MimeType: "text/plain", Purpose: "user_data", ExpiresAt: "2099-01-01T00:00:00Z", Metadata: metadata,
	})
	check(complete, err)
	_, err = client.UploadFileReader(t.Context(), &FileReaderUploadRequest{Reader: strings.NewReader("x"), Size: 1})
	check(map[string]string{"file": "file application/octet-stream x"}, err)
}

func TestUploadFileReaderStreamsKnownLengthAndRejectsLyingSize(t *testing.T) {
	payload := bytes.Repeat([]byte("streaming-file"), 256<<10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > 1000 && r.ContentLength <= int64(len(payload)) {
			t.Fatalf("multipart Content-Length = %d, want file plus envelope", r.ContentLength)
		}
		reader, err := r.MultipartReader()
		if err != nil {
			t.Fatal(err)
		}
		var received int64
		for {
			part, partErr := reader.NextPart()
			if partErr == io.EOF {
				break
			}
			if partErr != nil {
				break
			}
			if part.FormName() == "file" {
				received, err = io.Copy(io.Discard, part)
				if err != nil {
					break
				}
			}
		}
		if received != int64(len(payload)) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"pl_file_stream","object":"file","bytes":1,"created_at":1,"filename":"stream.bin","purpose":"user_data","polaris":{"sha256":"sha","mime_type":"application/octet-stream","project_id":"p","has_inline_bytes":false,"has_blob_backing":true}}`))
	}))
	defer server.Close()
	client := newTestClient(t, server.URL)
	response, err := client.UploadFileReader(context.Background(), &FileReaderUploadRequest{
		Reader: bytes.NewReader(payload), Size: int64(len(payload)), Filename: "stream.bin", Purpose: "user_data",
	})
	if err != nil || response.ID != "pl_file_stream" {
		t.Fatalf("UploadFileReader() response = %#v, error = %v", response, err)
	}

	for _, test := range []struct {
		name string
		body string
		size int64
		want string
	}{
		{name: "short", body: "abc", size: 4, want: "shorter than declared size 4 (read 3)"},
		{name: "long", body: "abcde", size: 4, want: "longer than declared size 4"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := client.UploadFileReader(context.Background(), &FileReaderUploadRequest{
				Reader: strings.NewReader(test.body), Size: test.size, Filename: "file.txt",
			})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("UploadFileReader() error = %v", err)
			}
		})
	}
}

func TestFileCRUDMethods(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/files":
			if r.URL.Query().Get("limit") != "1" || r.URL.Query().Get("purpose") != "user_data" {
				t.Fatalf("unexpected list query %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"object":"list","data":[],"has_more":false}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/files/pl_file_test":
			_, _ = w.Write([]byte(`{"id":"pl_file_test","object":"file","bytes":1,"created_at":1744329600,"filename":"a.txt","purpose":"user_data","polaris":{"sha256":"sha","mime_type":"text/plain","project_id":"proj","has_inline_bytes":true,"has_blob_backing":false}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/files/pl_file_test":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/files":
			if got := r.Header.Get("Idempotency-Key"); got != "url-attempt-1" {
				t.Fatalf("Idempotency-Key = %q", got)
			}
			var buf bytes.Buffer
			_, _ = io.Copy(&buf, r.Body)
			if !strings.Contains(buf.String(), `"url":"https://example.test/file.txt"`) {
				t.Fatalf("unexpected URL upload payload %q", buf.String())
			}
			_, _ = w.Write([]byte(`{"id":"pl_file_url","object":"file","bytes":1,"created_at":1744329600,"filename":"file.txt","purpose":"user_data","polaris":{"sha256":"sha","mime_type":"text/plain","project_id":"proj","has_inline_bytes":true,"has_blob_backing":false}}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	if _, err := client.ListFiles(context.Background(), &ListFilesParams{Limit: 1, Purpose: "user_data"}); err != nil {
		t.Fatalf("ListFiles() error = %v", err)
	}
	if _, err := client.GetFile(context.Background(), "pl_file_test"); err != nil {
		t.Fatalf("GetFile() error = %v", err)
	}
	if _, err := client.UploadFileURL(context.Background(), &FileURLUploadRequest{URL: "https://example.test/file.txt", IdempotencyKey: "url-attempt-1", Purpose: "user_data"}); err != nil {
		t.Fatalf("UploadFileURL() error = %v", err)
	}
	if err := client.DeleteFile(context.Background(), "pl_file_test"); err != nil {
		t.Fatalf("DeleteFile() error = %v", err)
	}
}

func TestFileUploadsRejectInvalidIdempotencyKeysBeforeRequest(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer server.Close()
	client := newTestClient(t, server.URL)

	for _, key := range []string{"   ", strings.Repeat("x", 256), "line\nbreak"} {
		if _, err := client.UploadFileReader(context.Background(), &FileReaderUploadRequest{
			Reader: strings.NewReader("x"), Size: 1, IdempotencyKey: key,
		}); err == nil {
			t.Fatalf("UploadFileReader(%q) unexpectedly succeeded", key)
		}
		if _, err := client.UploadFileURL(context.Background(), &FileURLUploadRequest{
			URL: "https://example.test/file", IdempotencyKey: key,
		}); err == nil {
			t.Fatalf("UploadFileURL(%q) unexpectedly succeeded", key)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("server calls = %d, want 0", got)
	}
}

func TestDownloadFileContentDoesNotForwardAuthorizationCrossOrigin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "" {
			t.Fatalf("unexpected cross-origin Authorization header %q", got)
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("content"))
	}))
	defer server.Close()

	client := newTestClient(t, "https://example.test", WithAPIKey("secret"))
	data, contentType, err := client.DownloadFileContent(context.Background(), server.URL+"/content")
	if err != nil {
		t.Fatalf("DownloadFileContent() error = %v", err)
	}
	if string(data) != "content" || !strings.HasPrefix(contentType, "text/plain") {
		t.Fatalf("unexpected content data=%q contentType=%q", data, contentType)
	}
}

func TestDownloadFileContentSendsAuthorizationToGatewayOrigin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("unexpected Authorization header %q", got)
		}
		_, _ = w.Write([]byte("content"))
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, WithAPIKey("secret"))
	data, _, err := client.DownloadFileContent(context.Background(), "/content")
	if err != nil {
		t.Fatalf("DownloadFileContent() error = %v", err)
	}
	if string(data) != "content" {
		t.Fatalf("data = %q", data)
	}
}

func TestDownloadFileContentRejectsCrossOriginRedirect(t *testing.T) {
	var destinationCalls atomic.Int64
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		destinationCalls.Add(1)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Fatalf("unexpected redirected Authorization header %q", got)
		}
		_, _ = w.Write([]byte("redirected"))
	}))
	defer destination.Close()

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("unexpected gateway Authorization header %q", got)
		}
		http.Redirect(w, r, destination.URL+"/content", http.StatusFound)
	}))
	defer gateway.Close()

	client := newTestClient(t, gateway.URL, WithAPIKey("secret"))
	_, _, err := client.DownloadFileContent(context.Background(), "/content")
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.StatusCode != http.StatusFound {
		t.Fatalf("DownloadFileContent() error = %#v", err)
	}
	if destinationCalls.Load() != 0 {
		t.Fatalf("redirect destination calls = %d", destinationCalls.Load())
	}
}

func TestDownloadFileContentEnforcesResponseLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("too large"))
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, WithMaxResponseBytes(3))
	_, _, err := client.DownloadFileContent(context.Background(), "/content")
	if err == nil || !strings.Contains(err.Error(), "exceeds 3 bytes") {
		t.Fatalf("DownloadFileContent() error = %v, want size-limit error", err)
	}
}

func TestOpenFileContentReturnsOwnedUnbufferedBody(t *testing.T) {
	body := &trackingReadCloser{Reader: strings.NewReader("streamed content")}
	client, err := New("https://gateway.example.test", WithAPIKey("secret"), WithHTTPClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("Authorization") != "Bearer secret" {
				t.Fatalf("Authorization = %q", req.Header.Get("Authorization"))
			}
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: 16,
				Header: http.Header{
					"Content-Type":   []string{"application/octet-stream"},
					"Content-Length": []string{"16"},
					"Content-Digest": []string{"sha-256=:digest:"},
				},
				Body: body,
			}, nil
		}),
	}))
	if err != nil {
		t.Fatal(err)
	}
	content, err := client.OpenFileContent(context.Background(), "/v1/files/id/content?token=x")
	if err != nil {
		t.Fatal(err)
	}
	if body.read.Load() != 0 {
		t.Fatalf("body was buffered before return: %d reads", body.read.Load())
	}
	if content.ContentLength != 16 || content.ContentDigest == "" {
		t.Fatalf("metadata = %#v", content)
	}
	if _, err := io.ReadAll(content.Body); err != nil {
		t.Fatal(err)
	}
	if err := content.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if body.closed.Load() != 1 {
		t.Fatalf("body close count = %d", body.closed.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type trackingReadCloser struct {
	io.Reader
	read   atomic.Int64
	closed atomic.Int64
}

func (b *trackingReadCloser) Read(payload []byte) (int, error) {
	b.read.Add(1)
	return b.Reader.Read(payload)
}

func (b *trackingReadCloser) Close() error {
	b.closed.Add(1)
	return nil
}
