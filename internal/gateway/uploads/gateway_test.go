package uploads

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/sqlite"
	"github.com/gin-gonic/gin"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.ReleaseMode)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const (
	project     = "project"
	inlineLimit = 100  // larger files go to the object store
	uploadLimit = 4000 // largest file
)

// large is a text that goes to the object store.
var large = strings.Repeat("A line of a larger file.\n", 100)

// gateway serves the files API with a real database and a directory as object store.
type gateway struct {
	t       *testing.T
	engine  http.Handler
	handler *Handler
	config  *config.Config
	auth    middleware.AuthContext // of every request
	db      *database
	objects string // directory
	outcome middleware.RequestOutcome
}

func newGateway(t *testing.T, adapt func(cfg *config.Config)) *gateway {
	t.Helper()
	cfg := config.Default()
	cfg.Auth.Mode = config.AuthModeProject
	cfg.Security.TokenSigning = config.KeySetConfig{ActiveKeyID: "first", Keys: map[string]string{"first": strings.Repeat("1", 32)}}
	cfg.Files.Ingestion.MaxUploadBytes = uploadLimit
	cfg.Files.Storage.InlineMaxBytes = inlineLimit
	cfg.Files.Storage.BlobStore, cfg.Files.Storage.DiskPath = "disk", t.TempDir()
	if adapt != nil {
		adapt(&cfg)
	}
	g := &gateway{
		t: t, config: &cfg, db: openDatabase(t), objects: cfg.Files.Storage.DiskPath,
		auth: middleware.AuthContext{Mode: string(cfg.Auth.Mode), OrganizationID: "organization", ProjectID: project, KeyID: "key"},
	}
	holder := gwruntime.NewHolder(&cfg, nil)
	// A closed logger stores each event at once.
	audit := store.NewAsyncAuditLogger(g.db, slog.New(slog.DiscardHandler), store.LoggerConfig{})
	if err := audit.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Runtime: holder, Store: g.db, Audit: audit}
	if cfg.Auth.Mode != config.AuthModeProject {
		deps.Evaluation = g.db
	}
	g.handler = New(deps)
	engine := gin.New()
	engine.Use(
		middleware.Recovery(slog.New(slog.DiscardHandler)),
		func(c *gin.Context) {
			middleware.SetRequestID(c, "request")
			middleware.SetAuthContext(c, g.auth)
			middleware.SetRuntimeSnapshot(c, holder.Current())
			defer func() { g.outcome, _ = middleware.GetRequestOutcome(c) }()
			c.Next()
		},
		middleware.ExecutionScope(reliability.NewManager(reliability.Config{}, nil)),
	)
	engine.POST("/v1/files", httputil.Handle(g.handler.Upload))
	engine.GET("/v1/files", httputil.Handle(g.handler.List))
	engine.GET("/v1/files/:id", httputil.Handle(g.handler.Get))
	engine.DELETE("/v1/files/:id", httputil.Handle(g.handler.Delete))
	engine.GET("/v1/files/:id/content", httputil.Handle(g.handler.Content))
	g.engine = contracttest.Handler(t, engine)
	return g
}

func evaluation(cfg *config.Config) { cfg.Auth.Mode = config.AuthModeStatic }

// database is a real one that a test can make fail.
type database struct {
	*sqlite.Store
	before func(method string) error // or nil
	later  time.Duration             // how far its clock is ahead for claims

	mu     sync.Mutex
	events []store.AuditEvent
}

func openDatabase(t *testing.T) *database {
	t.Helper()
	opened, err := sqlite.New(config.StoreConfig{DSN: filepath.Join(t.TempDir(), "polaris.db"), MaxConnections: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	if err := opened.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{project, "other"} {
		if err := opened.CreateProject(t.Context(), store.Project{ID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	return &database{Store: opened}
}

func (d *database) check(method string) error {
	if d.before == nil {
		return nil
	}
	return d.before(method)
}

func (d *database) CreateFile(ctx context.Context, file store.File) error {
	if err := d.check("CreateFile"); err != nil {
		return err
	}
	return d.Store.CreateFile(ctx, file)
}

func (d *database) BeginFileBlobUpload(ctx context.Context, file store.File, cleanupAfter time.Time) error {
	if err := d.check("BeginFileBlobUpload"); err != nil {
		return err
	}
	return d.Store.BeginFileBlobUpload(ctx, file, cleanupAfter)
}

func (d *database) CommitFileBlobUpload(ctx context.Context, id string, at time.Time) error {
	if err := d.check("CommitFileBlobUpload"); err != nil {
		return err
	}
	return d.Store.CommitFileBlobUpload(ctx, id, at)
}

func (d *database) ClaimFileUpload(ctx context.Context, claim store.FileUploadClaim, now time.Time) (store.FileUploadClaimResult, error) {
	if err := d.check("ClaimFileUpload"); err != nil {
		return store.FileUploadClaimResult{}, err
	}
	claim.LeaseExpiresAt, claim.ExpiresAt = claim.LeaseExpiresAt.Add(d.later), claim.ExpiresAt.Add(d.later)
	return d.Store.ClaimFileUpload(ctx, claim, now.Add(d.later))
}

func (d *database) CompleteFileUpload(ctx context.Context, projectID, key, inputHash, id string, token int64, at time.Time) error {
	if err := d.check("CompleteFileUpload"); err != nil {
		return err
	}
	return d.Store.CompleteFileUpload(ctx, projectID, key, inputHash, id, token, at)
}

func (d *database) GetFileMetadataForProject(ctx context.Context, id, projectID string) (*store.File, error) {
	if err := d.check("GetFileMetadataForProject"); err != nil {
		return nil, err
	}
	return d.Store.GetFileMetadataForProject(ctx, id, projectID)
}

func (d *database) GetFileForProject(ctx context.Context, id, projectID string) (*store.File, error) {
	if err := d.check("GetFileForProject"); err != nil {
		return nil, err
	}
	return d.Store.GetFileForProject(ctx, id, projectID)
}

func (d *database) ListFiles(ctx context.Context, filter store.FileFilter) ([]store.File, error) {
	if err := d.check("ListFiles"); err != nil {
		return nil, err
	}
	return d.Store.ListFiles(ctx, filter)
}

func (d *database) TombstoneFile(ctx context.Context, id string, at time.Time) error {
	if err := d.check("TombstoneFile"); err != nil {
		return err
	}
	return d.Store.TombstoneFile(ctx, id, at)
}

func (d *database) GetProject(ctx context.Context, id string) (*store.Project, error) {
	if err := d.check("GetProject"); err != nil {
		return nil, err
	}
	return d.Store.GetProject(ctx, id)
}

func (d *database) CreateProject(ctx context.Context, project store.Project) error {
	if err := d.check("CreateProject"); err != nil {
		return err
	}
	return d.Store.CreateProject(ctx, project)
}

func (d *database) ListBudgets(ctx context.Context, projectID string) ([]store.Budget, error) {
	if err := d.check("ListBudgets"); err != nil {
		return nil, err
	}
	return d.Store.ListBudgets(ctx, projectID)
}

func (d *database) SumProjectFileBytes(ctx context.Context, projectID string) (int64, error) {
	if err := d.check("SumProjectFileBytes"); err != nil {
		return 0, err
	}
	return d.Store.SumProjectFileBytes(ctx, projectID)
}

func (d *database) CountProjectFiles(ctx context.Context, projectID string) (int64, error) {
	if err := d.check("CountProjectFiles"); err != nil {
		return 0, err
	}
	return d.Store.CountProjectFiles(ctx, projectID)
}

func (d *database) LogAuditEventBatch(ctx context.Context, events []store.AuditEvent) error {
	if err := cmp.Or(d.check("LogAuditEventBatch"), ctx.Err()); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = append(d.events, events...)
	return nil
}

// audited returns the kinds of the audit events so far.
func (d *database) audited() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var kinds []string
	for _, event := range d.events {
		kinds = append(kinds, event.Kind)
	}
	return kinds
}

// failing makes one method of the database fail.
func (g *gateway) failing(method string, err error) {
	g.db.before = func(called string) error {
		if called == method {
			return err
		}
		return nil
	}
}

// form is an upload.
type form struct {
	name, contentType, content string
	fields                     map[string]string
	key                        string // Idempotency-Key; "" = a new one, "-" = none
}

func (f form) request(t *testing.T) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, name := range sortedKeys(f.fields) {
		if err := writer.WriteField(name, f.fields[name]); err != nil {
			t.Fatal(err)
		}
	}
	header := textproto.MIMEHeader{"Content-Disposition": {mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": f.name})}}
	if f.contentType != "" {
		header.Set("Content-Type", f.contentType)
	}
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(part, f.content)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/files", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	switch f.key {
	case "":
		request.Header.Set(keyHeader, rand.Text())
	case "-":
	default:
		request.Header.Set(keyHeader, f.key)
	}
	return request
}

func sortedKeys(values map[string]string) []string {
	var names []string
	for name := range values {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (g *gateway) do(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	g.engine.ServeHTTP(response, request)
	return response
}

func (g *gateway) call(method, path string) *httptest.ResponseRecorder {
	return g.do(httptest.NewRequestWithContext(g.t.Context(), method, path, nil))
}

func (g *gateway) send(f form) *httptest.ResponseRecorder {
	g.t.Helper()
	return g.do(f.request(g.t))
}

// upload stores a file and returns its document.
func (g *gateway) upload(f form) document {
	g.t.Helper()
	return wantDocument(g.t, g.send(f))
}

func wantDocument(t *testing.T, response *httptest.ResponseRecorder) document {
	t.Helper()
	var uploaded document
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	return uploaded
}

type refusal struct {
	Error struct {
		Type    string         `json:"type"`
		Code    string         `json:"code"`
		Param   string         `json:"param"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

func wantRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code, param string) refusal {
	t.Helper()
	var got refusal
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatalf("status = %d: %s", response.Code, response.Body)
	}
	if response.Code != status || got.Error.Code != code || got.Error.Param != param {
		t.Fatalf("status = %d: %s\nwant %d %s with param %q", response.Code, response.Body, status, code, param)
	}
	return got
}

// stored returns the paths of the objects in the object store.
func (g *gateway) stored() []string {
	g.t.Helper()
	var paths []string
	err := filepath.WalkDir(g.objects, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			paths = append(paths, path)
		}
		return err
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return paths
}
