package uploads

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestLifeOfAFile(t *testing.T) {
	for name, content := range map[string]string{"in the database": "small", "in the object store": large} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, nil)
			uploaded := g.upload(form{name: "notes.md", contentType: "text/markdown; charset=utf-8", content: content, fields: map[string]string{
				"purpose": "assistants", "metadata": `{"team":"search"}`, "expires_at": "2099-01-01T01:00:00+01:00",
			}})
			digest := sha256.Sum256([]byte(content))
			expires := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
			if got := uploaded; !strings.HasPrefix(got.ID, files.IDPrefix) || got.Object != "file" || got.Bytes != int64(len(content)) ||
				got.Filename != "notes.md" || got.Purpose != modality.FilePurposeAssistants || time.Since(time.Unix(got.CreatedAt, 0)) > time.Minute {
				t.Fatalf("document = %+v", got)
			}
			inline := content != large
			if got := uploaded.Polaris; got.SHA256 != hex.EncodeToString(digest[:]) || got.MimeType != "text/markdown" || got.ProjectID != project ||
				got.ExpiresAt == nil || *got.ExpiresAt != expires || got.HasInlineBytes != inline || got.HasBlobBacking == inline || got.Metadata["team"] != "search" {
				t.Fatalf("details = %+v", got)
			}
			if g.outcome.Modality != modality.ModalityFiles || g.outcome.StatusCode != http.StatusOK {
				t.Fatalf("outcome = %+v", g.outcome)
			}
			if objects := g.stored(); inline != (len(objects) == 0) {
				t.Fatalf("objects = %q", objects)
			}

			link := uploaded.Polaris.ContentURL
			found := wantDocument(t, g.call(http.MethodGet, "/v1/files/"+uploaded.ID))
			found.Polaris.ContentURL = link // each answer has a new one
			if !reflect.DeepEqual(found, uploaded) {
				t.Fatalf("Get() = %+v, want %+v", found, uploaded)
			}

			download := g.call(http.MethodGet, link)
			if download.Code != http.StatusOK || download.Body.String() != content {
				t.Fatalf("download = %d %q", download.Code, download.Body)
			}
			for header, want := range map[string]string{
				"Content-Type": "text/markdown", "Content-Length": fmt.Sprint(len(content)),
				"Content-Disposition": "attachment; filename=notes.md", "X-Content-Type-Options": "nosniff",
				"Content-Security-Policy": "sandbox; default-src 'none'", "Cache-Control": "private, no-store",
				"Content-Digest": "sha-256=:" + base64.StdEncoding.EncodeToString(digest[:]) + ":",
				"Etag":           `"sha256-` + hex.EncodeToString(digest[:]) + `"`,
			} {
				if got := download.Header().Get(header); got != want {
					t.Errorf("%s = %q, want %q", header, got, want)
				}
			}

			if deleted := g.call(http.MethodDelete, "/v1/files/"+uploaded.ID); deleted.Code != http.StatusNoContent || deleted.Body.Len() != 0 {
				t.Fatalf("Delete() = %d %s", deleted.Code, deleted.Body)
			}
			for _, request := range [][2]string{{http.MethodGet, "/v1/files/" + uploaded.ID}, {http.MethodDelete, "/v1/files/" + uploaded.ID}, {http.MethodGet, link}} {
				wantRefusal(t, g.call(request[0], request[1]), http.StatusNotFound, "file_not_found", "id")
			}
			if want := []string{"file.upload", "file.content_download", "file.delete"}; !slices.Equal(g.db.audited(), want) {
				t.Fatalf("audited %q, want %q", g.db.audited(), want)
			}
			event := g.db.events[0]
			var metadata map[string]any
			if err := json.Unmarshal([]byte(event.MetadataJSON), &metadata); err != nil || metadata["polaris_id"] != uploaded.ID ||
				metadata["mime_type"] != "text/markdown" || metadata["size"] != float64(len(content)) {
				t.Fatalf("metadata = %s, %v", event.MetadataJSON, err)
			}
			if event.OrganizationID != "organization" || event.ProjectID != project || event.ActorKeyID != "key" ||
				event.RequestID != "request" || event.ResourceType != "file" || event.ResourceID != uploaded.ID {
				t.Fatalf("event = %+v", event)
			}
		})
	}
}

func TestList(t *testing.T) {
	g := newGateway(t, nil)
	type page struct {
		Object  string     `json:"object"`
		Data    []document `json:"data"`
		HasMore bool       `json:"has_more"`
	}
	list := func(query string) (page, []string) {
		t.Helper()
		response := g.call(http.MethodGet, "/v1/files"+query)
		var got page
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != http.StatusOK || got.Object != "list" || got.Data == nil {
			t.Fatalf("%s: status = %d: %s", query, response.Code, response.Body)
		}
		var names []string
		for _, file := range got.Data {
			names = append(names, file.Filename)
		}
		return got, names
	}
	if _, names := list(""); len(names) != 0 {
		t.Fatalf("files = %q", names)
	}
	ids := map[string]string{}
	for _, name := range []string{"a", "b", "c"} {
		purpose := map[string]string{"b": "vision"}[name]
		ids[name] = g.upload(form{name: name, content: "text", fields: map[string]string{"purpose": purpose}}).ID
		time.Sleep(2 * time.Millisecond) // the ID contains the time
	}
	g.auth.ProjectID = "other"
	g.upload(form{name: "of another project", content: "text"})
	g.auth.ProjectID = project

	for query, want := range map[string]struct {
		names []string
		more  bool
	}{
		"":                               {[]string{"c", "b", "a"}, false},
		"?limit=3":                       {[]string{"c", "b", "a"}, false},
		"?limit=100":                     {[]string{"c", "b", "a"}, false},
		"?limit=2":                       {[]string{"c", "b"}, true},
		"?limit=2&after=" + ids["b"]:     {[]string{"a"}, false},
		"?after=" + ids["a"]:             {nil, false},
		"?purpose=vision":                {[]string{"b"}, false},
		"?purpose=user_data&limit=1":     {[]string{"c"}, true},
		"?limit=1&after=pl_file_ZZZZZZZ": {[]string{"c"}, true},
	} {
		if got, names := list(query); !slices.Equal(names, want.names) || got.HasMore != want.more {
			t.Errorf("%q: %q, more %t; want %+v", query, names, got.HasMore, want)
		}
	}
	for query, refused := range map[string][2]string{
		"?limit=0": {"invalid_limit", "limit"}, "?limit=101": {"invalid_limit", "limit"}, "?limit=x": {"invalid_limit", "limit"},
		"?purpose=x": {"invalid_purpose", "purpose"}, "?after=file-1": {"invalid_after", "after"}, "?after=pl_file_%00": {"invalid_after", "after"},
	} {
		wantRefusal(t, g.call(http.MethodGet, "/v1/files"+query), http.StatusBadRequest, refused[0], refused[1])
	}
}

func TestFilesOfOthers(t *testing.T) {
	g := newGateway(t, nil)
	mine := g.upload(form{name: "mine", content: "text"})
	g.auth.ProjectID = "other"
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		wantRefusal(t, g.call(method, "/v1/files/"+mine.ID), http.StatusNotFound, "file_not_found", "id")
	}
	wantRefusal(t, g.call(http.MethodGet, mine.Polaris.ContentURL), http.StatusNotFound, "file_not_found", "token")
	wantRefusal(t, g.call(http.MethodGet, "/v1/files/"+mine.ID+"/content"), http.StatusNotFound, "file_not_found", "id")
	// The database is not even asked for what cannot be an ID.
	g.failing("GetFileMetadataForProject", errors.New("asked"))
	for _, id := range []string{"file-abc", "pl_file_", "pl_file_%00", "pl_file_a%27b", "pl_file_a_", "pl_file_%C3%A9"} {
		wantRefusal(t, g.call(http.MethodGet, "/v1/files/"+id), http.StatusNotFound, "file_not_found", "id")
		wantRefusal(t, g.call(http.MethodGet, "/v1/files/"+id+"/content"), http.StatusNotFound, "file_not_found", "id")
	}
}

func TestWhoMayUseFiles(t *testing.T) {
	routes := [][2]string{{http.MethodPost, "/v1/files"}, {http.MethodGet, "/v1/files"}, {http.MethodGet, "/v1/files/pl_file_1"}, {http.MethodDelete, "/v1/files/pl_file_1"}, {http.MethodGet, "/v1/files/pl_file_1/content"}}
	for name, test := range map[string]struct {
		config func(*config.Config)
		auth   func(*middleware.AuthContext)
		status int
		code   string
	}{
		"switched off":   {config: func(cfg *config.Config) { cfg.Files.Enabled = false }, status: http.StatusNotFound, code: "files_disabled"},
		"no signing key": {config: func(cfg *config.Config) { cfg.Security.TokenSigning.ActiveKeyID = "gone" }, status: http.StatusServiceUnavailable, code: "token_signing_unavailable"},
		"only other requests": {auth: func(auth *middleware.AuthContext) {
			auth.AllowedModalities = []modality.Modality{modality.ModalityChat}
		}, status: http.StatusForbidden, code: "modality_not_allowed"},
		"no project":      {auth: func(auth *middleware.AuthContext) { auth.ProjectID = " " }, status: http.StatusServiceUnavailable, code: "project_identity_unavailable"},
		"no organization": {auth: func(auth *middleware.AuthContext) { auth.OrganizationID = "" }, status: http.StatusServiceUnavailable, code: "project_identity_unavailable"},
	} {
		g := newGateway(t, test.config)
		if test.auth != nil {
			test.auth(&g.auth)
		}
		for _, route := range routes {
			t.Run(name+" "+route[0]+" "+route[1], func(t *testing.T) {
				wantRefusal(t, g.call(route[0], route[1]), test.status, test.code, "")
			})
		}
	}
}

func TestExpiredFile(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) { cfg.Files.Lifecycle.DefaultTTL = time.Second })
	file := g.upload(form{name: "short", content: "text"})
	if file.Polaris.ExpiresAt == nil {
		t.Fatal("the file has no expiry")
	}
	time.Sleep(1100 * time.Millisecond)
	for _, request := range [][2]string{{http.MethodGet, "/v1/files/" + file.ID}, {http.MethodDelete, "/v1/files/" + file.ID}, {http.MethodGet, file.Polaris.ContentURL}} {
		wantRefusal(t, g.call(request[0], request[1]), http.StatusGone, "file_expired", "id")
	}
}

func TestDatabaseOutage(t *testing.T) {
	g := newGateway(t, nil)
	file := g.upload(form{name: "file", content: "text"})
	broken := errors.New("connection refused to db.internal")
	for method, request := range map[string]*http.Request{
		"ListFiles":                 httptest.NewRequest(http.MethodGet, "/v1/files", nil),
		"GetFileMetadataForProject": httptest.NewRequest(http.MethodGet, "/v1/files/"+file.ID, nil),
		"TombstoneFile":             httptest.NewRequest(http.MethodDelete, "/v1/files/"+file.ID, nil),
		"GetFileForProject":         httptest.NewRequest(http.MethodGet, file.Polaris.ContentURL, nil),
		"ClaimFileUpload":           form{name: "file", content: "text"}.request(t),
		"CreateFile":                form{name: "file", content: "text"}.request(t),
		"BeginFileBlobUpload":       form{name: "file", content: large}.request(t),
		"CommitFileBlobUpload":      form{name: "file", content: large}.request(t),
	} {
		t.Run(method, func(t *testing.T) {
			g.failing(method, broken)
			if got := wantRefusal(t, g.do(request), http.StatusServiceUnavailable, "store_unavailable", ""); strings.Contains(got.Error.Message, "db.internal") {
				t.Fatalf("message = %q", got.Error.Message)
			}
		})
	}
	t.Run("deleted by somebody else", func(t *testing.T) {
		g.failing("TombstoneFile", store.ErrNotFound)
		wantRefusal(t, g.call(http.MethodDelete, "/v1/files/"+file.ID), http.StatusNotFound, "file_not_found", "id")
	})
}

func TestAuditing(t *testing.T) {
	g := newGateway(t, nil)
	g.failing("LogAuditEventBatch", errors.New("connection lost"))
	g.upload(form{name: "file", content: "text"}) // does not depend on it
	g.db.before = nil
	g.handler.deps.Audit = nil
	g.upload(form{name: "file", content: "text"})
	if events := g.db.audited(); len(events) != 0 {
		t.Fatalf("events while auditing is off: %q", events)
	}
}
