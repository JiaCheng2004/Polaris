package files

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/openai"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/blob"
	"github.com/JiaCheng2004/Polaris/internal/store/sqlite"
)

// deletedFile returns a deleted file whose copy at the provider is still there.
func deletedFile(t *testing.T, database *sqlite.Store, provider *fakeProvider) store.File {
	t.Helper()
	file := storeFile(t, database, "content")
	if _, err := resolve(t.Context(), Resolver{Store: database, Registry: provider}, file, testModel); err != nil {
		t.Fatal(err)
	}
	tombstone(t, database, file)
	return file
}

func tombstone(t *testing.T, database *sqlite.Store, file store.File) {
	t.Helper()
	if err := database.TombstoneFile(t.Context(), file.PolarisID, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func wantResult(t *testing.T, got, want CleanupResult) {
	t.Helper()
	if got != want {
		t.Fatalf("cleanup result = %+v, want %+v", got, want)
	}
}

func TestSweepDeletesEveryTraceOfAFile(t *testing.T) {
	cfg := diskConfig(t)
	database, provider := newDatabase(t), newFakeProvider()
	file := storeBlobFile(t, database, cfg, "content")
	kept := storeBlobFile(t, database, cfg, "content")
	for _, model := range []string{"one", "two"} {
		if _, err := resolve(t.Context(), Resolver{Store: database, Registry: provider, Config: cfg.Files}, file, model); err != nil {
			t.Fatal(err)
		}
	}
	wantResult(t, sweep(t, database, cfg, provider), CleanupResult{})
	tombstone(t, database, file)
	wantResult(t, sweep(t, database, cfg, provider), CleanupResult{Completed: 3, FilesFinalized: 1})
	wantResult(t, sweep(t, database, cfg, provider), CleanupResult{})
	blobs, err := ActiveBlobStore(cfg.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := blobs.Get(t.Context(), file.BlobKey); !errors.Is(err, blob.ErrNotFound) || len(provider.files) != 0 {
		t.Fatalf("left over: object %v, provider files %v", err, provider.files)
	}
	if _, err := (Resolver{Store: database, Config: cfg.Files}).resolveInline(t.Context(), &kept); err != nil {
		t.Fatalf("the other file was damaged: %v", err)
	}
}

// backlogStore has many rows for every step.
type backlogStore struct {
	CleanupStore
	uploads, expired, claims, reaped, tasks int
}

func take(rows *int, limit int) int64 {
	taken := min(*rows, limit)
	*rows -= taken
	return int64(taken)
}

func (s *backlogStore) TombstoneAbandonedFileUploads(_ context.Context, _ time.Time, limit int) (int64, error) {
	return take(&s.uploads, limit), nil
}

func (s *backlogStore) TombstoneExpiredFiles(_ context.Context, _ time.Time, limit int) (int64, error) {
	return take(&s.expired, limit), nil
}

func (s *backlogStore) PurgeFileUploadClaims(_ context.Context, _ time.Time, limit int) (int64, error) {
	return take(&s.claims, limit), nil
}

func (s *backlogStore) ReapFileProviderMaterializations(_ context.Context, _ time.Time, limit int) ([]store.FileProviderMaterializationClaim, error) {
	return make([]store.FileProviderMaterializationClaim, take(&s.reaped, limit)), nil
}

func (s *backlogStore) ClaimFileCleanupTask(_ context.Context, now time.Time, _ time.Duration) (*store.FileCleanupTask, error) {
	if take(&s.tasks, 1) == 0 {
		return nil, nil
	}
	return &store.FileCleanupTask{Kind: store.FileCleanupProvider, ProviderExpiresAt: &now}, nil
}

func (s *backlogStore) CompleteFileCleanupTask(context.Context, string, int64, time.Time) (bool, error) {
	return true, nil
}

func TestSweepCatchesUpWithABacklog(t *testing.T) {
	captureLog(t)
	database := &backlogStore{uploads: 250, expired: 1000, claims: 99, reaped: 101, tasks: 777}
	wantResult(t, sweep(t, database, &config.Config{}, newFakeProvider()), CleanupResult{
		UploadsTombstoned: 250, ExpiredTombstoned: 1000, UploadClaimsPurged: 99, ProviderUploadsReaped: 101, Completed: 777, FilesFinalized: 777,
	})
}

func TestSweepEndsWhatHasCrashed(t *testing.T) {
	output := captureLog(t)
	cfg := diskConfig(t)
	database, provider := newDatabase(t), newFakeProvider()
	past := time.Now().Add(-time.Hour)

	upload := newFile("content")
	namespaces, err := BlobStoreNamespaces(cfg)
	if err != nil {
		t.Fatal(err)
	}
	upload.BlobKey, upload.BlobNamespace, upload.LifecycleState = "projects/project/crashed", namespaces[0], store.FileLifecycleStaging
	if err := database.BeginFileBlobUpload(t.Context(), upload, past); err != nil {
		t.Fatal(err)
	}
	putBlob(t, cfg, upload.BlobKey, "content")
	claim := store.FileUploadClaim{
		ProjectID: testProject, Key: "key", InputHash: "hash", PolarisID: "pl_file_old",
		LeaseExpiresAt: past.Add(-2 * time.Hour), ExpiresAt: past.Add(-time.Hour),
	}
	if _, err := database.ClaimFileUpload(t.Context(), claim, past.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		// The clock of this test starts in the past.
		file := storeFile(t, database, "other content")
		claimElsewhere(t, database, file, time.Minute)
	})
	wantResult(t, sweep(t, database, cfg, provider), CleanupResult{
		UploadsTombstoned: 1, UploadClaimsPurged: 1, ProviderUploadsReaped: 1, Completed: 1, FilesFinalized: 1,
	})
	if !strings.Contains(output.String(), "may have left a file") || !strings.Contains(output.String(), "provider="+testProvider) {
		t.Fatalf("log = %s", output)
	}
}

// Some providers refuse to delete a file that has expired, and its account may
// have left the configuration.
func TestExpiredProviderFileNeedsNoDeletion(t *testing.T) {
	database, provider := newDatabase(t), newFakeProvider()
	provider.answer = func(_ context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
		expired := time.Now().Add(-time.Second)
		uploaded.ExpiresAt = &expired
		return uploaded, nil
	}
	provider.remove = func(context.Context, string) error { return errors.New("permission denied") }
	deletedFile(t, database, provider)
	provider.scopes = nil
	wantResult(t, sweep(t, database, &config.Config{}, provider), CleanupResult{Completed: 1, FilesFinalized: 1})
}

// One that expires later is still there.
func TestProviderFileIsDeletedBeforeItExpires(t *testing.T) {
	database, provider := newDatabase(t), newFakeProvider()
	provider.answer = func(_ context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
		uploaded.ExpiresAt = new(time.Now().Add(time.Hour))
		return uploaded, nil
	}
	deletedFile(t, database, provider)
	wantResult(t, sweep(t, database, &config.Config{}, provider), CleanupResult{Completed: 1, FilesFinalized: 1})
	if len(provider.files) != 0 {
		t.Errorf("the provider still has %v", provider.files)
	}
}

func TestFailedDeletionIsLoggedAndRepeatedLater(t *testing.T) {
	output := captureLog(t)
	synctest.Test(t, func(t *testing.T) {
		database, provider := newDatabase(t), newFakeProvider()
		file := deletedFile(t, database, provider)
		provider.remove = func(context.Context, string) error {
			return fmt.Errorf("delete: %w", &url.Error{Op: "Delete", URL: "https://provider.example/files/1?key=secret", Err: errors.New("connection refused")})
		}
		wantResult(t, sweep(t, database, &config.Config{}, provider), CleanupResult{Retried: 1})
		for _, want := range []string{"task_id=", file.PolarisID, "kind=provider", "provider=" + testProvider, "attempt=1", "connection refused"} {
			if !strings.Contains(output.String(), want) {
				t.Errorf("the log does not contain %q: %s", want, output)
			}
		}
		if strings.Contains(output.String(), "secret") {
			t.Errorf("the log has a credential: %s", output)
		}
		provider.remove = nil
		time.Sleep(2 * time.Second)
		wantResult(t, sweep(t, database, &config.Config{}, provider), CleanupResult{Completed: 1, FilesFinalized: 1})
	})
}

func TestDeletionWaitsForItsAuthority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := diskConfig(t)
		database, provider := newDatabase(t), newFakeProvider()
		tombstone(t, database, storeBlobFile(t, database, cfg, "content"))
		deletedFile(t, database, provider)
		scopes := provider.scopes
		provider.scopes, cfg.Files.Storage.DeploymentID = []string{"another scope"}, "another"
		wantResult(t, sweep(t, database, cfg, provider), CleanupResult{Retried: 2})
		if len(provider.files) != 1 {
			t.Fatal("the file was deleted under another account")
		}
		provider.scopes, cfg.Files.Storage.DeploymentID = scopes, "test"
		time.Sleep(2 * time.Second)
		wantResult(t, sweep(t, database, cfg, provider), CleanupResult{Completed: 2, FilesFinalized: 2})
	})
}

func TestDeletionHasATimeLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		database, provider := newDatabase(t), newFakeProvider()
		deletedFile(t, database, provider)
		provider.remove = func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }
		began := time.Now()
		wantResult(t, sweep(t, database, &config.Config{}, provider), CleanupResult{Retried: 1})
		if waited := time.Since(began); waited != cleanupTaskLimit {
			t.Fatalf("waited %v", waited)
		}
		// The delay counts from the end of the attempt.
		wantResult(t, sweep(t, database, &config.Config{}, provider), CleanupResult{})
	})
}

func TestDeletionIsRecordedAfterTheCallerHasLeft(t *testing.T) {
	database, provider := newDatabase(t), newFakeProvider()
	deletedFile(t, database, provider)
	ctx, cancel := context.WithCancel(t.Context())
	provider.remove = func(context.Context, string) error { cancel(); return nil }
	result, _ := Cleaner{Store: database}.Sweep(ctx, &config.Config{}, provider)
	wantResult(t, result, CleanupResult{Completed: 1, FilesFinalized: 1})
}

type failingStep struct{ *sqlite.Store }

func (failingStep) TombstoneExpiredFiles(context.Context, time.Time, int) (int64, error) {
	return 0, errors.New("step failed")
}

func TestSweepGoesOnAfterAFailedStep(t *testing.T) {
	database, provider := newDatabase(t), newFakeProvider()
	deletedFile(t, database, provider)
	result, err := Cleaner{Store: failingStep{database}}.Sweep(t.Context(), &config.Config{}, provider)
	if err == nil || !strings.Contains(err.Error(), "tombstone expired files: step failed") {
		t.Fatalf("Sweep() error = %v", err)
	}
	wantResult(t, result, CleanupResult{Completed: 1, FilesFinalized: 1})
	for _, cleaner := range []Cleaner{{}, {Store: database}} {
		if _, err := cleaner.Sweep(t.Context(), nil, provider); err == nil {
			t.Errorf("%+v ran without a store and a config", cleaner)
		}
	}
}

func TestEachDeletionPassesTheProviderGate(t *testing.T) {
	database, provider := newDatabase(t), newFakeProvider()
	provider.remove = func(ctx context.Context, _ string) error {
		attempt, err := execution.Begin(ctx, testProvider)
		if err == nil {
			attempt.Finish()
		}
		return err
	}
	deletedFile(t, database, provider)
	deletedFile(t, database, provider)
	ctx, gate := executiontest.Record(t.Context())
	sweep := func(want CleanupResult) {
		t.Helper()
		result, err := Cleaner{Store: database}.Sweep(ctx, &config.Config{}, provider)
		if err != nil {
			t.Fatal(err)
		}
		wantResult(t, result, want)
	}

	sweep(CleanupResult{Completed: 2, FilesFinalized: 2})
	admitted := "admit " + testProvider + " "
	if events := gate.Events(); !slices.Equal(events, []string{admitted, "finish", admitted, "finish"}) {
		t.Fatalf("two deletions = %q", events)
	}

	deletedFile(t, database, provider)
	gate.Refusal = errors.New("circuit open")
	sweep(CleanupResult{Retried: 1})
}

// The provider deletes the file, but the connection breaks before the answer.
func TestRepeatedDeletionOfAMissingFileSucceeds(t *testing.T) {
	database, provider := newDatabase(t), newFakeProvider()
	deletedFile(t, database, provider)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls++; r.Method != http.MethodDelete || r.URL.Path != "/files/provider-file-1" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if calls == 1 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	client := openai.NewClient(config.ProviderConfig{APIKey: "key", BaseURL: server.URL, Timeout: 5 * time.Second, Retry: config.RetryConfig{MaxAttempts: 1}})
	registry := adapterRegistry{provider, openai.NewFilesAdapter(client)}
	run := func(want CleanupResult) {
		result, err := Cleaner{Store: database}.Sweep(t.Context(), &config.Config{}, registry)
		if err != nil {
			t.Fatal(err)
		}
		wantResult(t, result, want)
	}
	run(CleanupResult{Retried: 1})
	time.Sleep(1300 * time.Millisecond) // The first delay is at most 1.25 seconds.
	run(CleanupResult{Completed: 1, FilesFinalized: 1})
}

func TestCleanupRetryDelayGrows(t *testing.T) {
	previous := time.Duration(0)
	for attempt := range 40 {
		delay := cleanupRetryDelay("task", attempt)
		if delay != cleanupRetryDelay("task", attempt) || delay < previous || delay < time.Second || delay > 75*time.Minute {
			t.Fatalf("delay before attempt %d = %v after %v", attempt+1, delay, previous)
		}
		previous = delay
	}
	if previous < time.Hour {
		t.Fatalf("the longest delay is %v", previous)
	}
}

func TestStartupRequiresTheAuthorityOfFilesInUse(t *testing.T) {
	database, provider := newDatabase(t), newFakeProvider()
	cfg := config.Default()
	cfg.Files.Storage = config.FileStorageConfig{BlobStore: "none"}
	resolver := Resolver{Store: database, Registry: provider}
	file := storeFile(t, database, "content")
	wantProviderFile(t, resolver, file, "provider-file-1")
	if err := ValidateCleanupAuthorities(t.Context(), database, &cfg, provider); err != nil {
		t.Fatal(err)
	}
	provider.scopes = []string{"rotated"}
	if err := ValidateCleanupAuthorities(t.Context(), database, &cfg, provider); err == nil || !strings.Contains(err.Error(), testProvider) {
		t.Fatalf("ValidateCleanupAuthorities() error = %v", err)
	}
}

// What a former account held no longer matters when the provider has deleted
// the file or the upload has crashed.
func TestStartupIgnoresLeftoversOfAFormerAccount(t *testing.T) {
	database, provider := newDatabase(t), newFakeProvider()
	cfg := config.Default()
	cfg.Files.Storage = config.FileStorageConfig{BlobStore: "none"}
	provider.answer = func(_ context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
		expired := time.Now().Add(-time.Second)
		uploaded.ExpiresAt = &expired
		return uploaded, nil
	}
	wantProviderFile(t, Resolver{Store: database, Registry: provider}, storeFile(t, database, "content"), "provider-file-1")
	deletedFile(t, database, provider)
	synctest.Test(t, func(t *testing.T) { claimElsewhere(t, database, storeFile(t, database, "content"), time.Minute) })
	provider.scopes = []string{"rotated"}
	if err := ValidateCleanupAuthorities(t.Context(), database, &cfg, provider); err != nil {
		t.Fatal(err)
	}
}
