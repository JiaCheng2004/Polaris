package uploads

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestRepeatedUpload(t *testing.T) {
	for name, content := range map[string]string{"in the database": "small", "in the object store": large} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, nil)
			upload := form{name: "file.txt", content: content, key: " key ", fields: map[string]string{"metadata": `{"a":"b"}`}}
			first := g.send(upload)
			uploaded := wantDocument(t, first)
			if first.Header().Get("Idempotency-Replayed") != "" {
				t.Fatal("the first upload is reported as a repetition")
			}
			again := g.send(upload)
			if repeated := wantDocument(t, again); repeated.ID != uploaded.ID || again.Header().Get("Idempotency-Replayed") != "true" {
				t.Fatalf("repeated upload = %+v, %q", repeated, again.Header())
			}
			if want := []string{"file.upload"}; !slices.Equal(g.db.audited(), want) {
				t.Fatalf("audited %q", g.db.audited())
			}

			for name, change := range map[string]func(*form){
				"content":  func(f *form) { f.content = "other" },
				"name":     func(f *form) { f.name = "other.txt" },
				"type":     func(f *form) { f.contentType = "text/csv" },
				"purpose":  func(f *form) { f.fields = map[string]string{"metadata": `{"a":"b"}`, "purpose": "vision"} },
				"metadata": func(f *form) { f.fields = nil },
				"expiry": func(f *form) {
					f.fields = map[string]string{"metadata": `{"a":"b"}`, "expires_at": "2099-01-01T00:00:00Z"}
				},
			} {
				t.Run("other "+name, func(t *testing.T) {
					other := upload
					change(&other)
					wantRefusal(t, g.send(other), http.StatusConflict, "idempotency_key_reuse", keyHeader)
				})
			}

			g.auth.ProjectID = "other"
			if elsewhere := g.upload(upload); elsewhere.ID == uploaded.ID {
				t.Fatal("projects share a key")
			}
			g.auth.ProjectID = project
			if response := g.call(http.MethodDelete, "/v1/files/"+uploaded.ID); response.Code != http.StatusNoContent {
				t.Fatalf("Delete() = %d", response.Code)
			}
			if fresh := g.upload(upload); fresh.ID == uploaded.ID {
				t.Fatal("the ID of a deleted file was used again")
			}
		})
	}
}

// The URL of a file is often good for a short time only.
func TestRepeatedUploadByURL(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) { cfg.Files.Ingestion.AllowURL = true })
	fetch := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/files", strings.NewReader(body))
		request.Header.Set(keyHeader, "key")
		return g.do(request)
	}
	const body = `{"url":"https://example.com/report?expires=60","filename":"report.txt","metadata":{"a":"b","c":"d"}}`
	g.handler.downloads = serves(http.StatusBadGateway, "text/plain", "try again")
	wantRefusal(t, fetch(body), http.StatusBadRequest, "invalid_url", "url")
	g.handler.downloads = serves(http.StatusOK, "text/plain", "the report")
	uploaded := wantDocument(t, fetch(body))

	g.handler.downloads = func(*config.Config) downloader {
		t.Error("the file is fetched again")
		return serves(http.StatusForbidden, "text/plain", "expired")(nil)
	}
	again := fetch(`{"metadata":{"c":"d","a":"b"},"filename":"report.txt","url":"https://example.com/report?expires=60"}`)
	if repeated := wantDocument(t, again); repeated.ID != uploaded.ID || again.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("repeated upload = %+v, %q", repeated, again.Header())
	}
	for _, other := range []string{
		strings.Replace(body, "report?", "another?", 1),
		strings.Replace(body, `"report.txt"`, `"other.txt"`, 1),
		strings.Replace(body, `{"url"`, `{"mime_type":"text/csv","url"`, 1),
	} {
		wantRefusal(t, fetch(other), http.StatusConflict, "idempotency_key_reuse", keyHeader)
	}
	wantRefusal(t, g.send(form{name: "report.txt", content: "the report", key: "key"}), http.StatusConflict, "idempotency_key_reuse", keyHeader)
}

func TestKeyOfAnUpload(t *testing.T) {
	untouched := func() *http.Request {
		request := httptest.NewRequest(http.MethodPost, "/v1/files", io.NopCloser(unread{t}))
		request.Header.Set("Content-Type", "multipart/form-data; boundary=b")
		return request
	}
	g := newGateway(t, func(cfg *config.Config) { cfg.Reliability.Idempotency.Enabled = true })
	wantRefusal(t, g.do(untouched()), http.StatusBadRequest, "idempotency_key_required", keyHeader)
	for _, key := range []string{strings.Repeat("k", 256), "k\xe9y"} {
		request := untouched()
		request.Header.Set(keyHeader, key)
		wantRefusal(t, g.do(request), http.StatusBadRequest, "invalid_idempotency_key", keyHeader)
	}
	g.upload(form{name: "file", content: "text", key: strings.Repeat("k", 255)})

	// Elsewhere it is optional.
	for _, adapt := range []func(*config.Config){
		func(cfg *config.Config) { cfg.Reliability.Idempotency.Enabled = false },
		func(cfg *config.Config) { cfg.Reliability.Idempotency.Enabled = true; evaluation(cfg) },
	} {
		g := newGateway(t, adapt)
		upload := form{name: "file", content: "text", key: "-"}
		if first, second := g.upload(upload), g.upload(upload); first.ID == second.ID {
			t.Fatal("uploads without a key are the same file")
		}
		upload.key = "key"
		if first, second := g.upload(upload), g.upload(upload); first.ID != second.ID {
			t.Fatal("uploads with a key are different files")
		}
	}
}

type unread struct{ t *testing.T }

func (body unread) Read([]byte) (int, error) {
	body.t.Error("the body was read")
	return 0, io.EOF
}

func TestSimultaneousUploads(t *testing.T) {
	g := newGateway(t, nil)
	started, proceed := make(chan struct{}), make(chan struct{})
	g.db.before = func(method string) error {
		if method == "CreateFile" {
			close(started)
			<-proceed
		}
		return nil
	}
	upload := form{name: "file", content: "text", key: "key"}
	var first document
	var done sync.WaitGroup
	done.Go(func() { first = g.upload(upload) })
	<-started
	second := g.send(upload)
	wantRefusal(t, second, http.StatusConflict, "idempotency_in_progress", keyHeader)
	if second.Header().Get("Retry-After") != "1" {
		t.Errorf("headers = %q", second.Header())
	}
	close(proceed)
	done.Wait()
	g.db.before = nil
	if g.upload(upload).ID != first.ID {
		t.Fatal("the key leads to another file")
	}
}

func TestUploadContinuedAfterACrash(t *testing.T) {
	g := newGateway(t, nil)
	// The process ends between the object store and the database, and nothing of what
	// it would do afterwards happens.
	crash := errors.New("crash")
	g.db.before = func(method string) error {
		if method == "CommitFileBlobUpload" {
			panic(crash)
		}
		return nil
	}
	upload := form{name: "file", content: large, key: "key"}
	if response := g.send(upload); response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", response.Code)
	}
	g.db.before = nil
	wantRefusal(t, g.send(upload), http.StatusConflict, "idempotency_in_progress", keyHeader)
	if len(g.stored()) != 1 {
		t.Fatalf("objects = %q", g.stored())
	}

	g.db.later = claimLease
	uploaded := g.upload(upload)
	if objects := g.stored(); len(objects) != 1 || !strings.Contains(objects[0], uploaded.ID) {
		t.Fatalf("objects = %q, file = %s", objects, uploaded.ID)
	}
	if download := g.call(http.MethodGet, uploaded.Polaris.ContentURL); download.Body.String() != large {
		t.Fatalf("download = %d", download.Code)
	}
}

func TestRepeatedUploadWithDefaultExpiry(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) { cfg.Files.Lifecycle.DefaultTTL = time.Hour })
	upload := form{name: "file", content: "text", key: "key", fields: map[string]string{"expires_at": ""}}
	first := g.upload(upload)
	time.Sleep(2 * time.Millisecond) // so that the gateway chooses another expiry
	if again := g.upload(upload); again.ID != first.ID || first.Polaris.ExpiresAt == nil {
		t.Fatalf("uploads = %+v, %+v", first, again)
	}
}

func TestCallerGoneAfterTheUpload(t *testing.T) {
	g := newGateway(t, nil)
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	g.db.before = func(method string) error {
		if method == "CompleteFileUpload" {
			hangUp()
		}
		return nil
	}
	upload := form{name: "file", content: "text", key: "key"}
	uploaded := wantDocument(t, g.do(upload.request(t).WithContext(ctx)))
	if want := []string{"file.upload"}; !slices.Equal(g.db.audited(), want) {
		t.Fatalf("audited %q", g.db.audited())
	}
	if g.upload(upload).ID != uploaded.ID {
		t.Fatal("the key does not lead to the file")
	}
}

func TestClaimThatCannotBeCompleted(t *testing.T) {
	g := newGateway(t, nil)
	g.failing("CompleteFileUpload", errors.New("connection lost"))
	upload := form{name: "file", content: "text", key: "key"}
	uploaded := g.upload(upload)
	if g.upload(upload).ID != uploaded.ID {
		t.Fatal("the key does not lead to the file")
	}
}

// claims is a store for one claim. Time in it is that of the test.
type claims struct {
	Store
	renewals []time.Time
	renew    error
	log      []string
}

func (c *claims) ClaimFileUpload(_ context.Context, claim store.FileUploadClaim, _ time.Time) (store.FileUploadClaimResult, error) {
	return store.FileUploadClaimResult{Outcome: store.FileUploadClaimAcquired, PolarisID: "pl_file_earlier", LeaseToken: 7}, nil
}

func (c *claims) RenewFileUpload(_ context.Context, _, _, _, id string, token int64, until time.Time) error {
	if id != "pl_file_earlier" || token != 7 {
		return errors.New("another claim")
	}
	c.renewals = append(c.renewals, until)
	return c.renew
}

func (c *claims) CompleteFileUpload(ctx context.Context, _, _, _, _ string, _ int64, _ time.Time) error {
	c.log = append(c.log, "completed")
	return ctx.Err()
}

func (c *claims) ReleaseFileUpload(ctx context.Context, _, _, _, _ string, _ int64) error {
	c.log = append(c.log, "released")
	return ctx.Err()
}

func TestLeaseOfALongUpload(t *testing.T) {
	takes := func(wait time.Duration) func(context.Context) error {
		return func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
				return nil
			}
		}
	}
	t.Run("renewed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			claims := &claims{}
			file := &store.File{PolarisID: "pl_file_new"}
			start := time.Now()
			earlier, err := New(Deps{Store: claims}).once(t.Context(), "key", 0, file, "hash", takes(12*time.Minute))
			if err != nil || earlier != nil || file.PolarisID != "pl_file_earlier" || !slices.Equal(claims.log, []string{"completed"}) {
				t.Fatalf("once() = %v, %v; file %s; %q", earlier, err, file.PolarisID, claims.log)
			}
			want := []time.Duration{20 * time.Minute, 25 * time.Minute}
			for i, until := range claims.renewals {
				if i >= len(want) || until.Sub(start) != want[i] {
					t.Fatalf("renewals = %v", claims.renewals)
				}
			}
			if len(claims.renewals) != len(want) {
				t.Fatalf("renewals = %v", claims.renewals)
			}
		})
	})
	t.Run("lost", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			claims := &claims{renew: store.ErrNotFound}
			start := time.Now()
			_, err := New(Deps{Store: claims}).once(t.Context(), "key", time.Minute, &store.File{}, "hash", takes(time.Hour))
			if got := apierror.From(err); got.Code != "file_idempotency_lease_lost" || got.Status != http.StatusServiceUnavailable || time.Since(start) != 10*time.Second {
				t.Fatalf("once() error = %v after %v", err, time.Since(start))
			}
			if !slices.Equal(claims.log, []string{"released"}) {
				t.Fatalf("log = %q", claims.log)
			}
		})
	})
	t.Run("renewal fails for a while", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			claims := &claims{renew: errors.New("connection lost")}
			if _, err := New(Deps{Store: claims}).once(t.Context(), "key", 0, &store.File{}, "hash", takes(12*time.Minute)); err != nil || len(claims.renewals) != 2 {
				t.Fatalf("once() error = %v, renewals = %v", err, claims.renewals)
			}
		})
	})
	t.Run("caller gone at the end", func(t *testing.T) {
		ctx, hangUp := context.WithCancel(t.Context())
		claims := &claims{}
		if _, err := New(Deps{Store: claims}).once(ctx, "key", 0, &store.File{}, "hash", func(context.Context) error { hangUp(); return nil }); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(claims.log, []string{"completed"}) {
			t.Fatalf("log = %q", claims.log)
		}
	})
}
