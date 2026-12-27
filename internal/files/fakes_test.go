package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/sqlite"
)

const (
	testProject  = "project"
	testProvider = "anthropic"
	testModel    = "anthropic/model"
)

// fakeProvider keeps uploaded files in memory. It is also the registry in which
// it is the only provider.
type fakeProvider struct {
	namespaces []string
	scopes     []string
	// read takes the content of an upload.
	read func(content io.Reader) ([]byte, error)
	// answer replaces the answer to an upload.
	answer func(ctx context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error)
	// remove runs before each deletion.
	remove func(ctx context.Context, id string) error

	mu      sync.Mutex
	files   map[string]string
	uploads int
	deleted []string
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{namespaces: []string{"namespace"}, scopes: []string{"scope"}, read: io.ReadAll, files: map[string]string{}}
}

func (p *fakeProvider) Materialize(ctx context.Context, request *modality.FileMaterializeRequest) (*modality.ProviderFileHandle, error) {
	content, err := p.read(request.Body)
	if err != nil {
		return nil, fmt.Errorf("send file: %w", err)
	}
	p.mu.Lock()
	p.uploads++
	uploaded := &modality.ProviderFileHandle{ProviderFileID: fmt.Sprintf("provider-file-%d", p.uploads)}
	p.files[uploaded.ProviderFileID] = string(content)
	p.mu.Unlock()
	if p.answer != nil {
		return p.answer(ctx, uploaded)
	}
	return uploaded, nil
}

func (p *fakeProvider) Delete(ctx context.Context, id string) error {
	if p.remove != nil {
		if err := p.remove(ctx, id); err != nil {
			return err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deleted = append(p.deleted, id)
	delete(p.files, id)
	return nil
}

func (p *fakeProvider) GetFilesAdapter(provider string) (modality.FilesAdapter, error) {
	if provider != testProvider && provider != "openai" {
		return nil, errors.New("no files adapter")
	}
	return p, nil
}

func (p *fakeProvider) FileHandleNamespaces(_, model, _ string, _ modality.FilePurpose) ([]string, error) {
	var namespaces []string
	for _, namespace := range p.namespaces {
		namespaces = append(namespaces, namespace+" "+model)
	}
	return namespaces, nil
}

func (p *fakeProvider) FileCleanupScopes(string) ([]string, error) { return p.scopes, nil }

func (p *fakeProvider) FormerFileScopes() map[string][]string { return nil }

func (p *fakeProvider) GetFileCleanupAdapter(_, scope string) (modality.FilesAdapter, error) {
	if !slices.Contains(p.scopes, scope) {
		return nil, errors.New("no cleanup adapter")
	}
	return p, nil
}

func newDatabase(t *testing.T) *sqlite.Store {
	t.Helper()
	database, err := sqlite.New(config.StoreConfig{DSN: filepath.Join(t.TempDir(), "files.db"), MaxConnections: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateProject(t.Context(), store.Project{ID: testProject, Name: "project"}); err != nil {
		t.Fatal(err)
	}
	return database
}

func newFile(content string) store.File {
	digest := sha256.Sum256([]byte(content))
	return store.File{
		PolarisID: "pl_file_" + uuid.New().String(), ProjectID: testProject, Sha256: hex.EncodeToString(digest[:]), Size: int64(len(content)),
		MimeType: "text/plain", OriginalFilename: "notes.txt", Purpose: modality.FilePurposeUserData, CreatedAt: time.Now().UTC(),
	}
}

func storeFile(t *testing.T, database *sqlite.Store, content string, changes ...func(*store.File)) store.File {
	t.Helper()
	file := newFile(content)
	file.InlineBytes = []byte(content)
	for _, change := range changes {
		change(&file)
	}
	if err := database.CreateFile(t.Context(), file); err != nil {
		t.Fatal(err)
	}
	return file
}

// storeBlobFile stores the content on disk, as large files are.
func storeBlobFile(t *testing.T, database *sqlite.Store, cfg *config.Config, content string) store.File {
	t.Helper()
	file := newFile(content)
	namespaces, err := BlobStoreNamespaces(cfg)
	if err != nil {
		t.Fatal(err)
	}
	file.BlobKey, file.BlobNamespace, file.LifecycleState = "projects/project/"+file.PolarisID, namespaces[0], store.FileLifecycleStaging
	if err := database.BeginFileBlobUpload(t.Context(), file, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	putBlob(t, cfg, file.BlobKey, content)
	if err := database.CommitFileBlobUpload(t.Context(), file.PolarisID, time.Now()); err != nil {
		t.Fatal(err)
	}
	return file
}

func putBlob(t *testing.T, cfg *config.Config, key, content string) {
	t.Helper()
	blobs, err := ActiveBlobStore(cfg.Files)
	if err != nil {
		t.Fatal(err)
	}
	if err := blobs.Put(t.Context(), key, strings.NewReader(content), int64(len(content)), "text/plain"); err != nil {
		t.Fatal(err)
	}
}

func diskConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Files.Storage = config.FileStorageConfig{BlobStore: "disk", DeploymentID: "test", DiskPath: t.TempDir()}
	cfg.Files.Materialize.InlineFallbackMax = 1 << 20
	return &cfg
}

func resolve(ctx context.Context, resolver Resolver, file store.File, model string) (*modality.FilePart, error) {
	return resolver.Resolve(ctx, &modality.FilePart{FileID: file.PolarisID}, file.ProjectID, testProvider, model)
}

func wantProviderFile(t *testing.T, resolver Resolver, file store.File, want string) {
	t.Helper()
	resolved, err := resolve(t.Context(), resolver, file, testModel)
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if resolved.Data != "" || resolved.FileID != want || resolved.MimeType != file.MimeType || resolved.Filename != file.OriginalFilename {
		t.Fatalf("Resolve() = %+v, want provider file %s", resolved, want)
	}
}

func wantCode(t *testing.T, err error, status int, code string) {
	t.Helper()
	var refusal *apierror.APIError
	if !errors.As(err, &refusal) || refusal.Status != status || refusal.Code != code {
		t.Fatalf("error = %#v, want %d %s", err, status, code)
	}
}

// sweep runs the cleaner and returns what it did.
func sweep(t *testing.T, database CleanupStore, cfg *config.Config, provider *fakeProvider) CleanupResult {
	t.Helper()
	result, err := Cleaner{Store: database}.Sweep(t.Context(), cfg, provider)
	if err != nil {
		t.Fatalf("Sweep() error = %v", err)
	}
	return result
}

// captureLog returns the log output of the test. Such a test must not run in
// parallel.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &output
}
