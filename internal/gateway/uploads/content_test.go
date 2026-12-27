package uploads

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestDownloadLink(t *testing.T) {
	g := newGateway(t, nil)
	file, other := g.upload(form{name: "file", content: "text"}), g.upload(form{name: "other", content: "other"})
	path, token, _ := strings.Cut(file.Polaris.ContentURL, "?token=")
	if response := g.call(http.MethodGet, path); response.Code != http.StatusOK || response.Body.String() != "text" {
		t.Errorf("download without a token = %d %s", response.Code, response.Body)
	}
	notFound := func(name, link string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			wantRefusal(t, g.call(http.MethodGet, link), http.StatusNotFound, "file_not_found", "token")
		})
	}
	last := "A"
	if strings.HasSuffix(token, last) {
		last = "B"
	}
	notFound("changed token", path+"?token="+token[:len(token)-1]+last)
	notFound("token of another file", strings.Replace(other.Polaris.ContentURL, other.ID, file.ID, 1))
	g.auth.KeyID = "another key"
	notFound("another credential", file.Polaris.ContentURL)
	g.auth.KeyID = "key"

	// Links stay valid while the old key is there.
	signing := &g.config.Security.TokenSigning
	signing.ActiveKeyID, signing.Keys["second"] = "second", strings.Repeat("2", 32)
	if response := g.call(http.MethodGet, file.Polaris.ContentURL); response.Code != http.StatusOK || response.Body.String() != "text" {
		t.Fatalf("download = %d %s", response.Code, response.Body)
	}
	delete(signing.Keys, "first")
	notFound("removed key", file.Polaris.ContentURL)

	g.config.Files.Downloads.TokenTTL = time.Nanosecond
	late := wantDocument(t, g.call(http.MethodGet, "/v1/files/"+file.ID))
	time.Sleep(time.Millisecond)
	wantRefusal(t, g.call(http.MethodGet, late.Polaris.ContentURL), http.StatusGone, "file_expired", "token")
}

func TestCredentials(t *testing.T) {
	who := &caller{}
	if got := who.credential(); got != "anonymous" {
		t.Errorf("credential = %q", got)
	}
	who.OwnerID = "owner"
	if got := who.credential(); got != "owner" {
		t.Errorf("credential = %q", got)
	}
	who.PrincipalID = "principal"
	if got := who.credential(); got != "principal" {
		t.Errorf("credential = %q", got)
	}
}

func TestStoredContentChanges(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) { cfg.Files.Ingestion.MaxUploadBytes = 1 << 20 })
	small := g.upload(form{name: "file", content: large})
	object := g.stored()[0]
	damaged := "a" + large[1:]
	for name, test := range map[string]struct {
		change func() error
		status int
		code   string
	}{
		"other content": {func() error { return os.WriteFile(object, []byte(damaged), 0o600) }, http.StatusBadGateway, "file_integrity_failed"},
		"cut off":       {func() error { return os.WriteFile(object, []byte(large[:10]), 0o600) }, http.StatusBadGateway, "file_integrity_failed"},
		"gone":          {func() error { return os.RemoveAll(filepath.Dir(object)) }, http.StatusNotFound, "file_not_found"},
		"not readable": {func() error {
			return errors.Join(os.RemoveAll(filepath.Dir(object)), os.WriteFile(filepath.Dir(object), nil, 0o600))
		}, http.StatusServiceUnavailable, "file_storage_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.RemoveAll(filepath.Dir(object)); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(object), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := test.change(); err != nil {
				t.Fatal(err)
			}
			g.db.events = nil
			param := map[string]string{"file_not_found": "id"}[test.code]
			response := g.call(http.MethodGet, small.Polaris.ContentURL)
			wantRefusal(t, response, test.status, test.code, param)
			for _, header := range []string{"Content-Disposition", "Content-Digest", "Etag"} {
				if response.Header().Get(header) != "" {
					t.Errorf("the error has the header %s", header)
				}
			}
			if len(g.db.events) != 0 {
				t.Errorf("audited %q", g.db.audited())
			}
		})
	}
	t.Run("unknown object store", func(t *testing.T) {
		g.config.Files.Storage.DeploymentID = "another"
		wantRefusal(t, g.call(http.MethodGet, small.Polaris.ContentURL), http.StatusServiceUnavailable, "file_storage_authority_unavailable", "")
	})
}

// The beginning of a large file is on its way when the damage shows. Whoever downloads
// it must notice.
func TestDamagedLargeFile(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) { cfg.Files.Ingestion.MaxUploadBytes = 1 << 20 })
	content := strings.Repeat("0123456789abcdef", 20_000)
	uploaded := g.upload(form{name: "file", content: content})
	server := httptest.NewServer(g.engine)
	t.Cleanup(server.Close)
	download := func() (int64, string, error) {
		t.Helper()
		response, err := http.Get(server.URL + uploaded.Polaris.ContentURL)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		return response.ContentLength, string(body), err
	}
	if length, body, err := download(); err != nil || body != content || length != int64(len(content)) {
		t.Fatalf("downloaded %d of %d bytes, %v", len(body), length, err)
	}
	if err := os.WriteFile(g.stored()[0], []byte(content[:len(content)-1]+"!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if length, body, err := download(); err == nil || len(body) >= len(content) || length != int64(len(content)) {
		t.Fatalf("downloaded %d of %d damaged bytes without an error", len(body), length)
	}
}

func TestCallerGoneDuringDownload(t *testing.T) {
	g := newGateway(t, nil)
	uploaded := g.upload(form{name: "file", content: "text"})
	response := &closedConnection{ResponseRecorder: httptest.NewRecorder()}
	func() {
		defer func() {
			if aborted := recover(); aborted != http.ErrAbortHandler {
				t.Errorf("the handler ended with %v", aborted)
			}
		}()
		g.engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, uploaded.Polaris.ContentURL, nil))
	}()
	if !slices.Contains(g.db.audited(), "file.content_download") {
		t.Fatalf("audited %q", g.db.audited())
	}
}

type closedConnection struct{ *httptest.ResponseRecorder }

func (*closedConnection) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestObjectNames(t *testing.T) {
	const digest = "9c56cc51b374c3ba189210d5b6d4bf57790d351c96c47c02190ecf1e430635ab"
	name := func(project, id string) string {
		return blobKey(&store.File{ProjectID: project, PolarisID: id, Sha256: digest})
	}
	// Stored files are found by these names, so they cannot change any more.
	if got, want := name("project-a", "pl_file_a"), "projects/0e3ffbf31db2e5b45f9fe42abf9ae60d/files/pl_file_a/sha256/9c/"+digest; got != want {
		t.Fatalf("name = %q, want %q", got, want)
	}
	if name("project-a", "pl_file_a") == name("project-b", "pl_file_a") || name("project-a", "pl_file_a") == name("project-a", "pl_file_b") {
		t.Fatal("two files have the same name")
	}
}
