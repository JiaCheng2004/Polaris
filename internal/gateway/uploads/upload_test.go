package uploads

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestRefusedForms(t *testing.T) {
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)
	g := newGateway(t, func(cfg *config.Config) {
		cfg.Files.Lifecycle.MaxTTL = time.Hour
	})
	with := func(name, value string) form {
		return form{name: "file.txt", content: large, fields: map[string]string{name: value}}
	}
	for name, test := range map[string]struct {
		form        form
		status      int
		code, param string
	}{
		"empty file":          {form{name: "file"}, 400, "empty_file", "file"},
		"too large":           {form{name: "file", content: strings.Repeat("x", uploadLimit+1)}, 413, "file_too_large", "file"},
		"no name":             {with("filename", strings.Repeat("ü", 256)), 400, "invalid_filename", "filename"},
		"name with a newline": {with("filename", "a\nb"), 400, "invalid_filename", "filename"},
		"name in Latin-1":     {with("filename", "caf\xe9.txt"), 400, "invalid_filename", "filename"},
		"purpose":             {with("purpose", "fun"), 400, "invalid_purpose", "purpose"},
		"metadata list":       {with("metadata", `["a"]`), 400, "invalid_metadata", "metadata"},
		"metadata number":     {with("metadata", `{"a":1}`), 400, "invalid_metadata", "metadata"},
		"metadata twice":      {with("metadata", `{"a":"1","a":"2"}`), 400, "invalid_metadata", "metadata"},
		"metadata with NUL":   {with("metadata", `{"a":"\u0000"}`), 400, "invalid_metadata", "metadata"},
		"metadata too large":  {with("metadata", `{"a":"`+strings.Repeat("x", maxMetadataBytes)+`"}`), 400, "invalid_metadata", "metadata"},
		"expiry":              {with("expires_at", "tomorrow"), 400, "invalid_expires_at", "expires_at"},
		"past expiry":         {with("expires_at", "2020-01-01T00:00:00Z"), 400, "invalid_expires_at", "expires_at"},
		"late expiry":         {with("expires_at", "2099-01-01T00:00:00Z"), 400, "file_expiry_too_long", "expires_at"},
		"media type":          {with("mime_type", "text"), 415, "unsupported_mime", "mime_type"},
		"another media type":  {with("mime_type", "image/png"), 415, "unsupported_mime", "mime_type"},
		"forbidden type":      {with("mime_type", "application/x-sh"), 415, "unsupported_mime", "mime_type"},
		"unknown field":       {with("name", "x"), 400, "unknown_multipart_field", "name"},
	} {
		t.Run(name, func(t *testing.T) {
			wantRefusal(t, g.send(test.form), test.status, test.code, test.param)
		})
	}

	t.Run("no file", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "/v1/files", strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"purpose\"\r\n\r\nuser_data\r\n--b--\r\n"))
		request.Header.Set("Content-Type", "multipart/form-data; boundary=b")
		request.Header.Set(keyHeader, "key")
		wantRefusal(t, g.do(request), http.StatusBadRequest, "missing_file", "file")
	})
	t.Run("broken form behind the file", func(t *testing.T) {
		request := form{name: "file.txt", content: large}.request(t)
		body, _ := io.ReadAll(request.Body)
		request.Body = io.NopCloser(bytes.NewReader(body[:len(body)-10]))
		wantRefusal(t, g.do(request), http.StatusBadRequest, "invalid_multipart", "")
	})
	t.Run("no boundary", func(t *testing.T) {
		request := form{name: "file.txt", content: "text"}.request(t)
		request.Header.Set("Content-Type", " Multipart/form-data")
		wantRefusal(t, g.do(request), http.StatusBadRequest, "invalid_multipart", "")
	})
	t.Run("neither form nor JSON", func(t *testing.T) {
		g.config.Files.Ingestion.AllowURL = true
		request := form{content: "text"}.request(t)
		request.Header.Set("Content-Type", "text/plain")
		wantRefusal(t, g.do(request), http.StatusBadRequest, "invalid_json", "")
	})

	if events := g.db.audited(); len(events) != 0 {
		t.Errorf("audited %q", events)
	}
	if objects := g.stored(); len(objects) != 0 {
		t.Errorf("objects = %q", objects)
	}
	if left, err := os.ReadDir(temporary); err != nil || len(left) != 0 {
		t.Errorf("files left: %v, %v", left, err)
	}
}

func TestUploadedNameAndPurpose(t *testing.T) {
	g := newGateway(t, nil)
	for name, test := range map[string]struct {
		sent, field, want string
	}{
		"path":           {"dir/notes.txt", "", "notes.txt"},
		"field":          {"original.txt", "renamed.txt", "renamed.txt"},
		"path in field":  {"original.txt", `C:\Users\me\renamed.txt`, "renamed.txt"},
		"blank field":    {"original.txt", " ", "original.txt"},
		"only a path":    {"original.txt", "a/..", "file"},
		"root":           {"original.txt", "/", "file"},
		"no name":        {"", "", "file"},
		"other alphabet": {"", "отчёт.txt", "отчёт.txt"},
		"long":           {"", strings.Repeat("ü", 255), strings.Repeat("ü", 255)},
	} {
		t.Run(name, func(t *testing.T) {
			uploaded := g.upload(form{name: test.sent, content: "text", fields: map[string]string{"filename": test.field}})
			if uploaded.Filename != test.want || uploaded.Purpose != "user_data" {
				t.Fatalf("name = %q, want %q; purpose = %q", uploaded.Filename, test.want, uploaded.Purpose)
			}
			if download := g.call(http.MethodGet, uploaded.Polaris.ContentURL); download.Code != http.StatusOK || !strings.HasPrefix(download.Header().Get("Content-Disposition"), "attachment; filename") {
				t.Fatalf("download = %d, %q", download.Code, download.Header())
			}
		})
	}
}

func TestLargestMetadata(t *testing.T) {
	value := strings.Repeat("x", maxMetadataBytes-1)
	uploaded := newGateway(t, nil).upload(form{name: "file", content: "text", fields: map[string]string{"metadata": `{"a":"` + value + `"}`}})
	if uploaded.Polaris.Metadata["a"] != value {
		t.Errorf("%d bytes of metadata are left", len(uploaded.Polaris.Metadata["a"]))
	}
}

func TestExpiry(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	limited := config.FileLifecycleConfig{DefaultTTL: 24 * time.Hour, MaxTTL: 72 * time.Hour}
	at := func(after time.Duration) string { return now.Add(after).Format(time.RFC3339Nano) }
	for name, test := range map[string]struct {
		requested  string
		lifecycle  config.FileLifecycleConfig
		production bool
		want       time.Duration // 0 = none
		code       string
	}{
		"default":                   {lifecycle: limited, production: true, want: 24 * time.Hour},
		"requested":                 {requested: at(48 * time.Hour), lifecycle: limited, production: true, want: 48 * time.Hour},
		"longest":                   {requested: at(72 * time.Hour), lifecycle: limited, want: 72 * time.Hour},
		"too long":                  {requested: at(72*time.Hour + time.Nanosecond), lifecycle: limited, code: "file_expiry_too_long"},
		"now":                       {requested: at(0), lifecycle: limited, code: "invalid_expires_at"},
		"in another time zone":      {requested: "2026-07-12T14:00:00+02:00", lifecycle: limited, want: 24 * time.Hour},
		"not a time":                {requested: "2026-07-12", lifecycle: limited, code: "invalid_expires_at"},
		"unconfigured":              {production: true, code: "file_retention_unconfigured"},
		"unconfigured, evaluation":  {},
		"requested without a limit": {requested: at(24 * 365 * time.Hour), want: 24 * 365 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := expiry(test.requested, test.lifecycle, test.production, now)
			if test.code != "" {
				if code := apierror.From(err).Code; code != test.code {
					t.Fatalf("error = %v, want %s", err, test.code)
				}
				return
			}
			if err != nil || (got == nil) != (test.want == 0) || got != nil && !got.Equal(now.Add(test.want)) {
				t.Fatalf("expiry = %v, %v; want %v", got, err, test.want)
			}
		})
	}
}

func TestWithoutObjectStore(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) { cfg.Files.Storage.BlobStore = "none" })
	t.Setenv("TMPDIR", t.TempDir()+"/missing") // is not needed then
	g.upload(form{name: "file", content: strings.Repeat("x", inlineLimit)})
	wantRefusal(t, g.send(form{name: "file", content: strings.Repeat("x", inlineLimit+1)}), http.StatusRequestEntityTooLarge, "file_too_large", "file")
}

func TestObjectStoreOutage(t *testing.T) {
	// The failed upload must not take the room for the next one.
	g := newGateway(t, func(cfg *config.Config) { cfg.Files.Storage.MaxProjectFiles = 1 })
	if err := os.Chmod(g.objects, 0o500); err != nil { // nothing can be created there
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(g.objects, 0o700) })
	upload := form{name: "file", content: large, key: "retried"}
	wantRefusal(t, g.send(upload), http.StatusServiceUnavailable, "file_storage_unavailable", "")
	if listed := g.call(http.MethodGet, "/v1/files"); !strings.Contains(listed.Body.String(), `"data":[]`) {
		t.Fatalf("files = %s", listed.Body)
	}
	if err := os.Chmod(g.objects, 0o700); err != nil {
		t.Fatal(err)
	}
	g.upload(upload) // the key is free again

	g = newGateway(t, func(cfg *config.Config) { cfg.Files.Storage.DiskPath = "" })
	wantRefusal(t, g.send(upload), http.StatusServiceUnavailable, "file_storage_unavailable", "")
	g = newGateway(t, func(cfg *config.Config) { cfg.Files.Lifecycle.Keys = nil })
	wantRefusal(t, g.send(upload), http.StatusServiceUnavailable, "file_storage_unavailable", "")
}

func TestFullTemporaryDirectory(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) { cfg.Files.Ingestion.AllowURL = true })
	t.Setenv("TMPDIR", t.TempDir()+"/missing")
	wantRefusal(t, g.send(form{name: "file", content: large}), http.StatusServiceUnavailable, "temporary_storage_unavailable", "")
	g.handler.downloads = serves(http.StatusOK, "text/plain", large)
	wantRefusal(t, g.fetch(`{"url":"https://example.com/file"}`), http.StatusServiceUnavailable, "temporary_storage_unavailable", "")
	g.upload(form{name: "file", content: "small files need no space there"})
}

func TestQuotas(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) {
		cfg.Files.Storage.MaxProjectBytes, cfg.Files.Storage.MaxProjectFiles = 3000, 2
		cfg.Files.Storage.MaxStagedBytes = 2600
	})
	first := g.upload(form{name: "file", content: large})
	refused := wantRefusal(t, g.send(form{name: "file", content: large}), http.StatusTooManyRequests, "file_quota_exceeded", "file")
	if details := refused.Error.Details; refused.Error.Type != "budget_exceeded" || details["current_file_bytes"] != float64(len(large)) ||
		details["next_file_bytes"] != float64(2*len(large)) || details["limit_file_bytes"] != 3000.0 || details["limit_file_count"] != 2.0 {
		t.Fatalf("error = %+v", refused.Error)
	}
	g.upload(form{name: "file", content: "text"})
	wantRefusal(t, g.send(form{name: "file", content: "text"}), http.StatusTooManyRequests, "file_quota_exceeded", "file")
	if response := g.call(http.MethodDelete, "/v1/files/"+first.ID); response.Code != http.StatusNoContent {
		t.Fatalf("Delete() = %d", response.Code)
	}
	wantRefusal(t, g.send(form{name: "file", content: large + large[:200]}), http.StatusTooManyRequests, "file_staging_capacity_exceeded", "file")
	g.upload(form{name: "file", content: large})
}

// serves is an origin that always gives the same answer.
func serves(status int, contentType, content string) func(*config.Config) downloader {
	return func(*config.Config) downloader {
		return origin(func(context.Context, string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(content))}, nil
		})
	}
}

type origin func(ctx context.Context, address string) (*http.Response, error)

func (get origin) Get(ctx context.Context, address string) (*http.Response, error) {
	return get(ctx, address)
}

func (origin) CloseIdleConnections() {}

func (g *gateway) fetch(body string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(g.t.Context(), http.MethodPost, "/v1/files", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(keyHeader, rand.Text())
	return g.do(request)
}

func TestUploadByURL(t *testing.T) {
	allowed := func(cfg *config.Config) { cfg.Files.Ingestion.AllowURL = true }
	const secret = "signature=5ecret"
	body := `{"url":"https://example.com/report?` + secret + `","filename":"report.csv","purpose":"assistants","metadata":{"a":"b"},"expires_at":"2099-01-01T00:00:00Z"}`

	t.Run("fetched", func(t *testing.T) {
		g := newGateway(t, allowed)
		var asked string
		g.handler.downloads = func(*config.Config) downloader {
			return origin(func(ctx context.Context, address string) (*http.Response, error) {
				asked = address
				return serves(http.StatusOK, "application/octet-stream", large)(nil).Get(ctx, address)
			})
		}
		response := g.fetch(body)
		uploaded := wantDocument(t, response)
		if uploaded.Filename != "report.csv" || uploaded.Purpose != "assistants" || uploaded.Polaris.MimeType != "text/csv" ||
			uploaded.Bytes != int64(len(large)) || uploaded.Polaris.Metadata["a"] != "b" || uploaded.Polaris.ExpiresAt == nil {
			t.Fatalf("document = %+v", uploaded)
		}
		if asked != "https://example.com/report?"+secret {
			t.Fatalf("asked for %q", asked)
		}
		stored, err := g.db.GetFileMetadataForProject(t.Context(), uploaded.ID, project)
		if err != nil || strings.Contains(fmt.Sprintf("%+v", stored)+response.Body.String(), secret) {
			t.Fatalf("the URL is known: %+v, %v", stored, err)
		}
	})

	t.Run("of the type that the origin names", func(t *testing.T) {
		g := newGateway(t, allowed)
		g.handler.downloads = serves(http.StatusOK, "text/markdown; charset=utf-8", "# Title")
		if uploaded := wantDocument(t, g.fetch(`{"url":"https://example.com/readme"}`)); uploaded.Polaris.MimeType != "text/markdown" {
			t.Errorf("document = %+v", uploaded)
		}
	})

	for name, test := range map[string]struct {
		body        string
		downloads   func(*config.Config) downloader
		status      int
		code, param string
	}{
		"no URL":        {`{"url":" "}`, nil, 400, "invalid_url", "url"},
		"unknown field": {`{"uri":"https://example.com"}`, nil, 400, "invalid_json", "uri"},
		"wrong type":    {`{"url":1}`, nil, 400, "invalid_json", "url"},
		"not JSON":      {`url=x`, nil, 400, "invalid_json", ""},
		"internal host": {`{"url":"https://127.0.0.1/admin"}`, safeDownloads, 422, "ssrf_blocked", "url"},
		"other scheme":  {`{"url":"file:///etc/passwd"}`, safeDownloads, 422, "ssrf_blocked", "url"},
		"error page":    {body, serves(http.StatusNotFound, "text/html", "not here"), 400, "invalid_url", "url"},
		"empty":         {body, serves(http.StatusOK, "text/csv", ""), 400, "empty_file", "url"},
		"too large":     {body, serves(http.StatusOK, "text/csv", strings.Repeat("x", uploadLimit+1)), 413, "file_too_large", "url"},
		"other content": {`{"url":"https://example.com","mime_type":"image/png"}`, serves(http.StatusOK, "image/png", "text"), 415, "unsupported_mime", "mime_type"},
		"metadata":      {`{"url":"https://example.com","metadata":{"a":"\u0000"}}`, serves(http.StatusOK, "text/csv", "a,b"), 400, "invalid_metadata", "metadata"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, allowed)
			g.handler.downloads = test.downloads
			wantRefusal(t, g.fetch(test.body), test.status, test.code, test.param)
		})
	}
	t.Run("switched off", func(t *testing.T) {
		wantRefusal(t, newGateway(t, nil).fetch(body), http.StatusForbidden, "url_ingestion_disabled", "url")
	})

	fails := func(err error) origin {
		return func(context.Context, string) (*http.Response, error) { return nil, err }
	}
	breaks := origin(func(context.Context, string) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}, nil
	})
	unreachable := &url.Error{Op: "Get", URL: "https://example.com/report?" + secret, Err: errors.New("no such host")}
	for name, download := range map[string]downloader{"unreachable": fails(unreachable), "broken off": breaks} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, allowed)
			g.handler.downloads = func(*config.Config) downloader { return download }
			wantRefusal(t, g.fetch(body), http.StatusBadRequest, "invalid_url", "url")
		})
	}
	if reported := apierror.From(fetchError(t.Context(), unreachable)); reported.Upstream != "no such host" {
		t.Errorf("the log says %q", reported.Upstream)
	}
	t.Run("caller gone", func(t *testing.T) {
		g := newGateway(t, allowed)
		ctx, hangUp := context.WithCancel(t.Context())
		g.handler.downloads = func(*config.Config) downloader {
			return origin(func(ctx context.Context, _ string) (*http.Response, error) {
				hangUp()
				return nil, ctx.Err()
			})
		}
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/files", strings.NewReader(body))
		request.Header.Set(keyHeader, "key")
		wantRefusal(t, g.do(request), 499, "client_disconnected", "")
	})
}

// connections counts what a download leaves open.
type connections struct {
	status          int
	clients, bodies int
}

func (c *connections) Get(context.Context, string) (*http.Response, error) {
	c.bodies++
	return &http.Response{StatusCode: c.status, Header: http.Header{"Content-Type": {"text/plain"}}, Body: openBody{strings.NewReader("text"), c}}, nil
}

func (c *connections) CloseIdleConnections() { c.clients-- }

type openBody struct {
	io.Reader
	of *connections
}

func (b openBody) Close() error { b.of.bodies--; return nil }

func TestDownloadsLeaveNoConnection(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) { cfg.Files.Ingestion.AllowURL = true })
	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		origin := &connections{status: status}
		g.handler.downloads = func(*config.Config) downloader { origin.clients++; return origin }
		g.fetch(`{"url":"https://example.com"}`)
		if origin.clients != 0 || origin.bodies != 0 {
			t.Errorf("after status %d %d clients and %d answers are open", status, origin.clients, origin.bodies)
		}
	}
}

// Large uploads are in files without a name, which stay open until they are closed.
func TestTemporaryFilesAreClosed(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) { cfg.Files.Ingestion.AllowURL = true })
	g.handler.downloads = serves(http.StatusOK, "text/plain", large)
	uploads := map[string]func() *httptest.ResponseRecorder{
		"stored":     func() *httptest.ResponseRecorder { return g.send(form{name: "file", content: large}) },
		"too large":  func() *httptest.ResponseRecorder { return g.send(form{content: strings.Repeat("x", uploadLimit+1)}) },
		"wrong type": func() *httptest.ResponseRecorder { return g.send(form{content: large, contentType: "image/png"}) },
		"wrong metadata": func() *httptest.ResponseRecorder {
			return g.send(form{content: large, fields: map[string]string{"metadata": "x"}})
		},
		"forbidden metadata": func() *httptest.ResponseRecorder {
			return g.send(form{content: large, fields: map[string]string{"metadata": `{"a":"\u0000"}`}})
		},
		"by URL": func() *httptest.ResponseRecorder { return g.fetch(`{"url":"https://example.com"}`) },
		"by URL, metadata": func() *httptest.ResponseRecorder {
			return g.fetch(`{"url":"https://example.com","metadata":{"a":"\u0000"}}`)
		},
	}
	open := func() int {
		entries, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Skip("the open files are not known here")
		}
		return len(entries)
	}
	defer debug.SetGCPercent(debug.SetGCPercent(-1)) // which would close them, too
	for name, upload := range uploads {
		upload()
		before := open()
		for range 20 {
			upload()
		}
		if left := open() - before; left > 10 {
			t.Errorf("%s: %d of 20 temporary files are still open", name, left)
		}
	}
}

func TestCallerGoneDuringUpload(t *testing.T) {
	g := newGateway(t, nil)
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	g.db.before = func(method string) error {
		if method == "BeginFileBlobUpload" {
			hangUp()
		}
		return nil
	}
	request := form{name: "file", content: large, key: "again"}.request(t).WithContext(ctx)
	wantRefusal(t, g.do(request), 499, "client_disconnected", "")

	g.db.before = nil
	if found, err := g.db.ListFiles(t.Context(), store.FileFilter{ProjectID: project}); err != nil || len(found) != 0 {
		t.Fatalf("files = %+v, %v", found, err)
	}
	g.upload(form{name: "file", content: large, key: "again"})
}
