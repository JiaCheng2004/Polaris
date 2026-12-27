package blob

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDiskStore(t *testing.T) {
	root := t.TempDir()
	store, err := NewDiskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	const key = "projects/project/files/file/digest"
	if _, _, err := store.Get(t.Context(), key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() of a missing object: error = %v", err)
	}
	if err := store.Delete(t.Context(), key); err != nil {
		t.Fatalf("Delete() of a missing object: error = %v", err)
	}
	for _, content := range []string{"first", "", "second version"} {
		if err := store.Put(t.Context(), key, strings.NewReader(content), int64(len(content)), "text/plain"); err != nil {
			t.Fatal(err)
		}
		wantContent(t, store, key, content)
	}
	if err := store.Put(t.Context(), key, strings.NewReader("too short"), 100, "text/plain"); err == nil {
		t.Fatal("Put() accepted a body that is shorter than its size")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := store.Put(cancelled, key, strings.NewReader("x"), 1, "text/plain"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put() after cancellation: error = %v", err)
	}
	wantContent(t, store, key, "second version")

	// Only a missing object is "not found". A fault must not look like one.
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Get(t.Context(), "file/below"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() below a regular file: error = %v", err)
	}
	if err := store.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Get(t.Context(), key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() after Delete(): error = %v", err)
	}
	if files, err := filepath.Glob(filepath.Join(root, "projects/project/files/file/*")); err != nil || len(files) != 0 {
		t.Fatalf("files that remain: %v, %v", files, err)
	}
}

// No key leads out of a store.
func TestStoresRefuseKeys(t *testing.T) {
	disk, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, store := range map[string]BlobStore{"disk": disk, "s3": s3Store(t, "http://127.0.0.1:1")} {
		for _, key := range []string{"", ".", "..", "../outside", "a/../../outside", "a/./b", "a//b", "a/", "/etc/passwd", `a\..\b`, "a\xff"} {
			for operation, err := range map[string]error{
				"Put":    store.Put(t.Context(), key, strings.NewReader(""), 0, "text/plain"),
				"Get":    func() error { _, _, err := store.Get(t.Context(), key); return err }(),
				"Delete": store.Delete(t.Context(), key),
			} {
				if err == nil || !strings.Contains(err.Error(), "invalid blob key") {
					t.Errorf("%s: %s(%q) error = %v", name, operation, key, err)
				}
			}
		}
	}
}

func wantContent(t *testing.T, store BlobStore, key, want string) {
	t.Helper()
	body, size, err := store.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = body.Close() }()
	content, err := io.ReadAll(body)
	if err != nil || string(content) != want || size != int64(len(want)) {
		t.Fatalf("Get() = %q (size %d), %v; want %q", content, size, err, want)
	}
}

func TestS3GetDistinguishesAMissingObjectFromAFault(t *testing.T) {
	xmlError := func(code string) string { return "<Error><Code>" + code + "</Code><Message>m</Message></Error>" }
	for name, test := range map[string]struct {
		status  int
		body    string
		missing bool
	}{
		"missing object":          {status: http.StatusNotFound, body: xmlError("NoSuchKey"), missing: true},
		"missing object, no body": {status: http.StatusNotFound, missing: true},
		"missing bucket":          {status: http.StatusNotFound, body: xmlError("NoSuchBucket")},
		"access denied":           {status: http.StatusForbidden, body: xmlError("AccessDenied")},
		"server fault":            {status: http.StatusInternalServerError, body: xmlError("InternalError")},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			_, _, err := s3Store(t, server.URL).Get(t.Context(), "key")
			if err == nil || errors.Is(err, ErrNotFound) != test.missing {
				t.Fatalf("Get() error = %v, want a missing object: %t", err, test.missing)
			}
		})
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	if _, _, err := s3Store(t, closed.URL).Get(t.Context(), "key"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() without a server: error = %v", err)
	}
}

func TestS3GetTakesOneRequest(t *testing.T) {
	content := strings.Repeat("content", 1<<16)
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/bucket/project/file" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		w.Header().Set("Last-Modified", "Mon, 02 Mar 2026 05:06:07 GMT")
		_, _ = io.WriteString(w, content)
	}))
	defer server.Close()
	wantContent(t, s3Store(t, server.URL), "project/file", content)
	if got := requests.Load(); got != 1 {
		t.Fatalf("Get() took %d requests", got)
	}
}

func TestS3DeleteRemovesTheObjectAndTheParts(t *testing.T) {
	for _, test := range []struct {
		object, list, abort int
		deleted             bool
	}{
		{http.StatusNoContent, http.StatusOK, http.StatusNoContent, true},
		{http.StatusNoContent, http.StatusForbidden, 0, true}, // the key may only write, read and delete objects
		{http.StatusNoContent, http.StatusNotImplemented, 0, true},
		{http.StatusNoContent, http.StatusOK, http.StatusForbidden, true},
		{http.StatusNoContent, http.StatusInternalServerError, 0, false},
		{http.StatusNoContent, http.StatusOK, http.StatusInternalServerError, false},
		{http.StatusForbidden, 0, 0, false},
	} {
		var requests []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			status, name := test.object, "object"
			switch {
			case r.Method == http.MethodGet && r.URL.Query().Has("uploads"):
				status, name = test.list, "list"
			case r.Method == http.MethodDelete && r.URL.Query().Has("uploadId"):
				status, name = test.abort, "abort "+r.URL.Path+" "+r.URL.Query().Get("uploadId")
			case r.Method != http.MethodDelete || r.URL.Path != "/bucket/project/file":
				t.Errorf("request = %s %s", r.Method, r.URL)
			}
			requests = append(requests, name)
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(status)
			if name == "list" && status == http.StatusOK {
				_, _ = io.WriteString(w, `<ListMultipartUploadsResult>
					<Upload><Key>project/file</Key><UploadId>one</UploadId></Upload>
					<Upload><Key>project/file-of-somebody-else</Key><UploadId>two</UploadId></Upload>
				</ListMultipartUploadsResult>`)
			}
		}))
		err := s3Store(t, server.URL).Delete(t.Context(), "project/file")
		server.Close()
		want := []string{"object"}
		if test.list != 0 {
			want = append(want, "list")
		}
		if test.abort != 0 {
			want = append(want, "abort /bucket/project/file one")
		}
		if (err == nil) != test.deleted || !slices.Equal(requests, want) {
			t.Errorf("%+v: Delete() error = %v after %q, want %q", test, err, requests, want)
		}
	}
}

func s3Store(t *testing.T, endpoint string) *S3Store {
	t.Helper()
	store, err := NewS3Store(S3Options{Endpoint: endpoint, Bucket: "bucket", Region: "us-east-1", AccessKeyID: "id", SecretAccessKey: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	return store
}
