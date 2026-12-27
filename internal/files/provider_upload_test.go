package files

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/openai"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/sqlite"
)

// brokenStore replaces single answers of the database.
type brokenStore struct {
	*sqlite.Store
	mu      sync.Mutex
	calls   map[string]int
	handles func() error
	commit  func(call int, err error) error
	abandon func() error
	renew   func(call int) error
}

func newBrokenStore(database *sqlite.Store) *brokenStore {
	return &brokenStore{Store: database, calls: map[string]int{}}
}

func (s *brokenStore) count(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[method]++
	return s.calls[method]
}

func (s *brokenStore) GetFileForProject(ctx context.Context, polarisID, projectID string) (*store.File, error) {
	s.count("content")
	return s.Store.GetFileForProject(ctx, polarisID, projectID)
}

func (s *brokenStore) ListFileProviderHandles(ctx context.Context, polarisID string) ([]store.FileProviderHandle, error) {
	s.count("handles")
	if s.handles != nil {
		if err := s.handles(); err != nil {
			return nil, err
		}
	}
	return s.Store.ListFileProviderHandles(ctx, polarisID)
}

func (s *brokenStore) ClaimFileProviderMaterialization(ctx context.Context, claim store.FileProviderMaterializationClaim, now time.Time) error {
	s.count("claim")
	return s.Store.ClaimFileProviderMaterialization(ctx, claim, now)
}

func (s *brokenStore) CommitFileProviderMaterialization(ctx context.Context, claimID string, handle store.FileProviderHandle, at time.Time) (store.FileProviderMaterializationResult, error) {
	call := s.count("commit")
	result, err := s.Store.CommitFileProviderMaterialization(ctx, claimID, handle, at)
	if s.commit != nil {
		if err = s.commit(call, err); err != nil {
			return store.FileProviderMaterializationResult{}, err
		}
	}
	return result, err
}

func (s *brokenStore) AbandonFileProviderMaterialization(ctx context.Context, claimID string, handle store.FileProviderHandle, at time.Time) error {
	if s.abandon != nil {
		if err := s.abandon(); err != nil {
			return err
		}
	}
	return s.Store.AbandonFileProviderMaterialization(ctx, claimID, handle, at)
}

func (s *brokenStore) RenewFileProviderMaterialization(ctx context.Context, claimID, polarisID, namespace string, until time.Time) error {
	call := s.count("renew")
	if s.renew != nil {
		if err := s.renew(call); err != nil {
			return err
		}
	}
	return s.Store.RenewFileProviderMaterialization(ctx, claimID, polarisID, namespace, until)
}

// claimElsewhere lets another server upload the file.
func claimElsewhere(t *testing.T, database *sqlite.Store, file store.File, lease time.Duration, changes ...func(*store.FileProviderMaterializationClaim)) store.FileProviderHandle {
	t.Helper()
	now := time.Now().UTC()
	claim := store.FileProviderMaterializationClaim{
		ClaimID: "elsewhere", PolarisID: file.PolarisID, Provider: testProvider, Namespace: "namespace " + testModel, CleanupScope: "scope",
		ModelID: testModel, Operation: fileMaterializeOperation, Purpose: file.Purpose, CreatedAt: now, LeaseExpiresAt: now.Add(lease),
	}
	for _, change := range changes {
		change(&claim)
	}
	if err := database.ClaimFileProviderMaterialization(t.Context(), claim, now); err != nil {
		t.Fatal(err)
	}
	return store.FileProviderHandle{
		PolarisID: file.PolarisID, Provider: claim.Provider, Namespace: claim.Namespace, CleanupScope: claim.CleanupScope,
		ModelID: claim.ModelID, Operation: claim.Operation, Purpose: claim.Purpose, ProviderFileID: "from-elsewhere",
		SizeBytes: file.Size, MimeType: file.MimeType, CreatedAt: now,
	}
}

func TestOneUploadServesAllLaterRequests(t *testing.T) {
	database := newBrokenStore(newDatabase(t))
	file := storeFile(t, database.Store, "content")
	provider := newFakeProvider()
	resolver := Resolver{Store: database, Registry: provider}
	wantProviderFile(t, resolver, file, "provider-file-1")
	if provider.files["provider-file-1"] != "content" {
		t.Fatalf("the provider has %q", provider.files)
	}
	database.calls = map[string]int{}
	wantProviderFile(t, resolver, file, "provider-file-1")
	if got := fmt.Sprint(database.calls); got != "map[handles:1]" {
		t.Fatalf("a request for an uploaded file made these calls: %s", got)
	}
}

func TestParallelRequestsUploadOnce(t *testing.T) {
	database := newDatabase(t)
	file := storeFile(t, database, "content")
	provider := newFakeProvider()
	var requests sync.WaitGroup
	for range 20 {
		requests.Go(func() {
			resolved, err := resolve(t.Context(), Resolver{Store: database, Registry: provider}, file, testModel)
			if err != nil || resolved.FileID != "provider-file-1" {
				t.Errorf("Resolve() = %+v, %v", resolved, err)
			}
		})
	}
	requests.Wait()
	if provider.uploads != 1 || len(materializeLocks.locks) != 0 {
		t.Fatalf("%d uploads, %d locks left", provider.uploads, len(materializeLocks.locks))
	}
}

func TestRequestWaitsForTheUploadOfAnotherServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		database := newBrokenStore(newDatabase(t))
		file := storeFile(t, database.Store, "content")
		handle := claimElsewhere(t, database.Store, file, time.Hour)
		provider := newFakeProvider()
		time.AfterFunc(20*time.Second, func() {
			if _, err := database.Store.CommitFileProviderMaterialization(t.Context(), "elsewhere", handle, time.Now()); err != nil {
				t.Errorf("commit elsewhere: %v", err)
			}
		})
		began := time.Now()
		wantProviderFile(t, Resolver{Store: database, Registry: provider}, file, "from-elsewhere")
		if waited := time.Since(began); waited > 22*time.Second || provider.uploads != 0 {
			t.Fatalf("waited %v, uploaded %d times", waited, provider.uploads)
		}
		if attempts := database.calls["claim"]; attempts > 25 {
			t.Fatalf("%d claim attempts in 20 seconds", attempts)
		}
	})
}

func TestCrashedUploadBlocksTheNextOneOnlyBriefly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		database := newDatabase(t)
		file := storeFile(t, database, "content")
		claimElsewhere(t, database, file, uploadLease)
		began := time.Now()
		wantProviderFile(t, Resolver{Store: database, Registry: newFakeProvider()}, file, "provider-file-1")
		if waited := time.Since(began); waited > uploadLease+2*uploadPollMax {
			t.Fatalf("the crashed upload blocked the file for %v", waited)
		}
	})
}

func TestWaitingEndsWithTheRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		database := newDatabase(t)
		file := storeFile(t, database, "content")
		uploading, finish := make(chan struct{}), make(chan struct{})
		provider := newFakeProvider()
		provider.answer = func(_ context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
			close(uploading)
			<-finish
			return uploaded, nil
		}
		resolver := Resolver{Store: database, Registry: provider}
		go func() { _, _ = resolve(t.Context(), resolver, file, testModel) }()
		<-uploading

		// The first request waits in this process, the second one in the database.
		other := storeFile(t, database, "other content")
		claimElsewhere(t, database, other, time.Hour)
		for _, waitFor := range []store.File{file, other} {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			began := time.Now()
			_, err := resolve(ctx, resolver, waitFor, testModel)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != 3*time.Second {
				t.Errorf("Resolve() returned %v after %v", err, time.Since(began))
			}
		}
		close(finish)
		synctest.Wait()
		if len(materializeLocks.locks) != 0 {
			t.Fatalf("%d locks left", len(materializeLocks.locks))
		}
	})
}

func TestFailedUploadLetsTheNextRequestTry(t *testing.T) {
	database := newDatabase(t)
	file := storeFile(t, database, "content")
	provider := newFakeProvider()
	resolver := Resolver{Store: database, Registry: provider}
	for _, test := range []struct {
		answer *modality.ProviderFileHandle
		err    error
		status int
		code   string
		reason string // for the operator
	}{
		{nil, errors.New("connection reset"), http.StatusBadGateway, "materialization_failed", "connection reset"},
		{nil, refusedUpload(), http.StatusBadGateway, "materialization_failed", "provider_rate_limited (status 429): slow down, organization 7"},
		{nil, apierror.NewError(http.StatusRequestEntityTooLarge, "invalid_request_error", "file_too_large", "file", "too large"), http.StatusRequestEntityTooLarge, "file_too_large", ""},
		{nil, nil, http.StatusBadGateway, "provider_invalid_response", ""},
		{&modality.ProviderFileHandle{ProviderFileID: " "}, nil, http.StatusBadGateway, "provider_invalid_response", ""},
	} {
		provider.answer = func(context.Context, *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
			return test.answer, test.err
		}
		_, err := resolve(t.Context(), resolver, file, testModel)
		wantCode(t, err, test.status, test.code)
		if refusal, _ := errors.AsType[*apierror.APIError](err); refusal.Upstream != test.reason {
			t.Errorf("%s: reason = %q, want %q", test.code, refusal.Upstream, test.reason)
		}
	}
	stop := errors.New("not allowed")
	resolver.BeforeMaterialize = func() error { return stop }
	if _, err := resolve(t.Context(), resolver, file, testModel); !errors.Is(err, stop) || provider.uploads != 5 {
		t.Fatalf("Resolve() error = %v after %d uploads", err, provider.uploads)
	}
	resolver.BeforeMaterialize, provider.answer = nil, nil
	wantProviderFile(t, resolver, file, "provider-file-6")
}

// refusedUpload is how an adapter reports that its provider refuses a file.
func refusedUpload() error {
	refusal := apierror.NewError(http.StatusTooManyRequests, "rate_limit_error", "provider_rate_limited", "", "The provider is busy.")
	refusal.Upstream = "slow down, organization 7"
	return refusal
}

// Nobody can tell then whether the provider already has the file.
func TestDatabaseOutageIsNoReasonToUploadAgain(t *testing.T) {
	database := newBrokenStore(newDatabase(t))
	file, provider := storeFile(t, database.Store, "content"), newFakeProvider()
	resolver := Resolver{Store: database, Registry: provider}
	for failing := 1; failing <= 2; failing++ { // before and after the request asks for its turn
		database.calls = map[string]int{}
		database.handles = func() error {
			if database.calls["handles"] == failing {
				return errors.New("database unavailable")
			}
			return nil
		}
		_, err := resolve(t.Context(), resolver, file, testModel)
		wantCode(t, err, http.StatusServiceUnavailable, "store_unavailable")
		if provider.uploads != 0 || database.calls["claim"] != 0 {
			t.Errorf("failure %d: %d uploads, calls %v", failing, provider.uploads, database.calls)
		}
	}
}

func TestUnusableProviderFileIsDeleted(t *testing.T) {
	withoutError := func(content io.Reader) ([]byte, error) {
		sent, _ := io.ReadAll(content)
		return sent, nil
	}
	for name, test := range map[string]struct {
		read   func(io.Reader) ([]byte, error)
		answer error
		digest string
		status int
		code   string
	}{
		"an invalid answer":                {read: io.ReadAll, answer: errors.New("invalid answer"), status: http.StatusBadGateway, code: "materialization_failed"},
		"an answer before the end":         {read: func(content io.Reader) ([]byte, error) { return io.ReadAll(io.LimitReader(content, 3)) }, status: http.StatusBadGateway, code: "materialization_failed"},
		"content with another digest":      {read: withoutError, digest: strings.Repeat("0", 64), status: http.StatusBadGateway, code: "file_integrity_failed"},
		"another digest, reported as such": {read: withoutError, answer: errors.New("upload failed"), digest: strings.Repeat("0", 64), status: http.StatusBadGateway, code: "file_integrity_failed"},
		"a recording that cannot be read": {read: io.ReadAll, answer: apierror.InvalidRequest("file_processing_failed", "file_id", "The provider could not process the file."),
			status: http.StatusBadRequest, code: "file_processing_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			database := newDatabase(t)
			file := storeFile(t, database, "content", func(file *store.File) { file.Sha256 = cmp.Or(test.digest, file.Sha256) })
			provider := newFakeProvider()
			provider.read = test.read
			provider.answer = func(_ context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
				return uploaded, test.answer
			}
			_, err := resolve(t.Context(), Resolver{Store: database, Registry: provider}, file, testModel)
			wantCode(t, err, test.status, test.code)
			if len(provider.deleted) != 0 {
				t.Errorf("deleted %v although the database remembers the file", provider.deleted)
			}
			if result := sweep(t, database, &config.Config{}, provider); result.Completed != 1 || len(provider.files) != 0 {
				t.Fatalf("cleanup = %+v, the provider still has %v", result, provider.files)
			}
		})
	}
}

func TestUnusableProviderFileIsDeletedDuringADatabaseOutage(t *testing.T) {
	output := captureLog(t)
	synctest.Test(t, func(t *testing.T) {
		database := newBrokenStore(newDatabase(t))
		database.abandon = func() error { return errors.New("database unavailable") }
		file := storeFile(t, database.Store, "content")
		provider := newFakeProvider()
		provider.answer = func(_ context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
			return uploaded, errors.New("invalid answer")
		}
		resolver := Resolver{Store: database, Registry: provider}
		_, err := resolve(t.Context(), resolver, file, testModel)
		wantCode(t, err, http.StatusBadGateway, "materialization_failed")
		if len(provider.files) != 0 || output.Len() != 0 {
			t.Fatalf("the provider still has %v; log: %s", provider.files, output)
		}

		provider.remove = func(context.Context, string) error {
			return &url.Error{Op: "Delete", URL: "https://provider.example/files?key=secret", Err: errors.New("provider unavailable")}
		}
		began := time.Now()
		_, err = resolve(t.Context(), resolver, file, testModel)
		if waited := time.Since(began); waited > uploadSaveLimit {
			t.Errorf("waited %v, although nobody else uploads the file", waited)
		}
		wantCode(t, err, http.StatusBadGateway, "materialization_failed")
		for _, want := range []string{file.PolarisID, "provider-file-2", "provider unavailable", "database unavailable"} {
			if !strings.Contains(output.String(), want) {
				t.Errorf("the log does not name %q: %s", want, output)
			}
		}
		if strings.Contains(output.String(), "secret") {
			t.Errorf("the log has a credential: %s", output)
		}
	})
}

func TestCommitWithALostAnswerIsRepeated(t *testing.T) {
	database := newBrokenStore(newDatabase(t))
	file := storeFile(t, database.Store, "content")
	database.commit = func(call int, err error) error {
		if call < 3 {
			return errors.New("connection lost")
		}
		return err
	}
	provider := newFakeProvider()
	wantProviderFile(t, Resolver{Store: database, Registry: provider}, file, "provider-file-1")
	if provider.uploads != 1 || len(provider.deleted) != 0 {
		t.Fatalf("%d uploads, deleted %v", provider.uploads, provider.deleted)
	}
}

func TestUploadIsRecordedAfterTheClientHasLeft(t *testing.T) {
	refusal := errors.New("invalid answer")
	for _, failed := range []bool{false, true} {
		database := newDatabase(t)
		file := storeFile(t, database, "content")
		provider := newFakeProvider()
		ctx, leave := context.WithCancel(t.Context())
		provider.answer = func(_ context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
			leave()
			if failed {
				return uploaded, refusal
			}
			return uploaded, nil
		}
		_, _ = resolve(ctx, Resolver{Store: database, Registry: provider}, file, testModel)
		sweep(t, database, &config.Config{}, provider)
		if failed != (len(provider.files) == 0) {
			t.Fatalf("failed upload: %t, the provider has %v", failed, provider.files)
		}
		handles, err := database.ListFileProviderHandles(t.Context(), file.PolarisID)
		if err != nil || failed != (len(handles) == 0) {
			t.Fatalf("failed upload: %t, handles %v, %v", failed, handles, err)
		}
	}
}

// Without an answer to the commit nobody knows whether other requests use the
// file already.
func TestProviderFileStaysWhenTheCommitIsUnknown(t *testing.T) {
	output := captureLog(t)
	synctest.Test(t, func(t *testing.T) {
		database := newBrokenStore(newDatabase(t))
		file := storeFile(t, database.Store, "content")
		database.commit = func(int, error) error { return errors.New("connection lost") }
		provider := newFakeProvider()
		began := time.Now()
		if _, err := resolve(t.Context(), Resolver{Store: database, Registry: provider}, file, testModel); err == nil {
			t.Fatal("Resolve() succeeded without an answer")
		}
		if waited := time.Since(began); waited > uploadSaveLimit {
			t.Fatalf("waited %v for the database", waited)
		}
		if len(provider.files) != 1 || !strings.Contains(output.String(), "provider-file-1") {
			t.Fatalf("the provider has %v; log: %s", provider.files, output)
		}
		wantProviderFile(t, Resolver{Store: database.Store, Registry: provider}, file, "provider-file-1")
	})
}

func TestFileDeletedDuringItsUpload(t *testing.T) {
	for _, purged := range []bool{false, true} {
		t.Run(fmt.Sprintf("purged=%t", purged), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				database := newBrokenStore(newDatabase(t))
				file := storeFile(t, database.Store, "content")
				provider := newFakeProvider()
				provider.answer = func(_ context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
					if err := database.TombstoneFile(t.Context(), file.PolarisID, time.Now()); err != nil {
						t.Error(err)
					}
					if purged {
						// The claim ran out, for example because the process was suspended.
						if _, err := database.ReapFileProviderMaterializations(t.Context(), time.Now().Add(time.Hour), 10); err != nil {
							t.Error(err)
						}
					}
					return uploaded, nil
				}
				_, err := resolve(t.Context(), Resolver{Store: database, Registry: provider}, file, testModel)
				wantCode(t, err, http.StatusNotFound, "file_not_found")
				sweep(t, database, &config.Config{}, provider)
				if len(provider.files) != 0 {
					t.Fatalf("the provider still has %v", provider.files)
				}
				if handles, err := database.ListFileProviderHandles(t.Context(), file.PolarisID); err != nil || len(handles) != 0 {
					t.Fatalf("handles left: %v, %v", handles, err)
				}
				if commits := database.calls["commit"]; commits != 1 {
					t.Errorf("tried %d times to record a file that is gone", commits)
				}
			})
		})
	}
}

func TestLongUploadKeepsItsClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		database := newBrokenStore(newDatabase(t))
		// A short outage of the database does not end the upload.
		database.renew = func(call int) error {
			if call%3 != 0 {
				return errors.New("database unavailable")
			}
			return nil
		}
		file := storeFile(t, database.Store, "content")
		provider := newFakeProvider()
		provider.answer = func(ctx context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
			for range 20 {
				time.Sleep(time.Minute)
				if reaped, err := database.ReapFileProviderMaterializations(t.Context(), time.Now(), 10); err != nil || len(reaped) != 0 || ctx.Err() != nil {
					t.Fatalf("lost the claim: %v, %v, %v", reaped, err, ctx.Err())
				}
			}
			return uploaded, nil
		}
		wantProviderFile(t, Resolver{Store: database, Registry: provider}, file, "provider-file-1")
	})
}

func TestLeaseIsNoLongerRenewedAfterItsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		renewals := 0
		ctx, stop := KeepLease(t.Context(), time.Minute, store.ErrFileMaterializationClaimLost, func(context.Context) error { renewals++; return nil })
		time.Sleep(150 * time.Second)
		stop()
		synctest.Wait()
		if renewals != 2 || ctx.Err() == nil {
			t.Errorf("%d renewals, context %v", renewals, ctx.Err())
		}
	})
}

func TestUploadStopsWhenItsClaimIsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		database := newDatabase(t)
		file := storeFile(t, database, "content")
		provider := newFakeProvider()
		provider.answer = func(ctx context.Context, _ *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
			if _, err := database.ReapFileProviderMaterializations(t.Context(), time.Now().Add(time.Hour), 10); err != nil {
				t.Error(err)
			}
			<-ctx.Done()
			return nil, context.Cause(ctx)
		}
		began := time.Now()
		_, err := resolve(t.Context(), Resolver{Store: database, Registry: provider}, file, testModel)
		wantCode(t, err, http.StatusBadGateway, "materialization_failed")
		if ran := time.Since(began); ran > uploadLeaseRenewal {
			t.Fatalf("the upload ran for %v without a claim", ran)
		}
	})
}

func TestHandleOfAnotherAccountIsNotUsed(t *testing.T) {
	database := newDatabase(t)
	file := storeFile(t, database, "content")
	provider := newFakeProvider()
	resolver := Resolver{Store: database, Registry: provider}
	wantProviderFile(t, resolver, file, "provider-file-1")
	// A second lifecycle key does not change the account.
	provider.namespaces = []string{"rotated", "namespace"}
	wantProviderFile(t, resolver, file, "provider-file-1")
	provider.namespaces = []string{"new account"}
	wantProviderFile(t, resolver, file, "provider-file-2")
	provider.namespaces = []string{"namespace"}
	wantProviderFile(t, resolver, file, "provider-file-1")
}

// changedConnection is the registry of a server that stores files in one account
// and only deletes them in the other.
type changedConnection struct {
	*fakeProvider
	former *fakeProvider
}

func (c changedConnection) FileCleanupScopes(string) ([]string, error) {
	return append(slices.Clone(c.scopes), c.former.scopes...), nil
}

func (c changedConnection) FormerFileScopes() map[string][]string {
	return map[string][]string{testProvider: c.former.scopes}
}

func (c changedConnection) GetFileCleanupAdapter(provider, scope string) (modality.FilesAdapter, error) {
	if slices.Contains(c.former.scopes, scope) {
		return c.former, nil
	}
	return c.fakeProvider.GetFileCleanupAdapter(provider, scope)
}

// Servers with the old and with the new connection run at the same time until all of
// them are restarted.
func TestCopiesDuringAChangeOfTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := config.Default()
		database := newDatabase(t)
		file := storeFile(t, database, "content")
		account := func(name string) *fakeProvider {
			provider := newFakeProvider()
			provider.namespaces, provider.scopes = []string{name}, []string{name + " scope"}
			return provider
		}
		former, next := account("former"), account("next")
		oldServer, newServer := changedConnection{former, next}, changedConnection{next, former}
		ask := func(server changedConnection) string {
			t.Helper()
			resolved, err := resolve(t.Context(), Resolver{Store: database, Registry: server, Config: cfg.Files}, file, testModel)
			if err != nil {
				t.Fatal(err)
			}
			return resolved.FileID
		}
		maintain := func(server changedConnection) {
			t.Helper()
			if _, err := (Cleaner{Store: database}).Sweep(t.Context(), &cfg, server); err != nil {
				t.Fatal(err)
			}
		}

		for range 23 {
			for _, server := range []changedConnection{oldServer, newServer} {
				ask(server)
				maintain(server)
			}
			time.Sleep(time.Hour)
		}
		if former.uploads != 1 || next.uploads != 1 {
			t.Fatalf("%d and %d uploads, want one to each account", former.uploads, next.uploads)
		}

		time.Sleep(2 * time.Hour)
		inUse := ask(oldServer)
		maintain(newServer)
		time.Sleep(cfg.Files.Lifecycle.UploadGracePeriod - time.Second)
		maintain(newServer)
		if former.files[inUse] == "" {
			t.Fatal("a request lost its file")
		}
		time.Sleep(time.Second)
		maintain(newServer)
		if len(former.files) != 0 || len(next.files) != 1 {
			t.Fatalf("the former account has %v, the new one %v", former.files, next.files)
		}
		// The former connection can leave the configuration.
		if err := ValidateCleanupAuthorities(t.Context(), database, &cfg, next); err != nil {
			t.Fatal(err)
		}
	})
}

// While an account is replaced, servers with the old and the new configuration
// can both upload a file.
func TestHandleOfTheActiveAccountHasPriority(t *testing.T) {
	database := newDatabase(t)
	file := storeFile(t, database, "content")
	for _, account := range []string{"one", "two"} {
		handle := claimElsewhere(t, database, file, time.Minute, func(claim *store.FileProviderMaterializationClaim) {
			claim.Namespace = account + " " + testModel
		})
		handle.ProviderFileID = account
		if _, err := database.CommitFileProviderMaterialization(t.Context(), "elsewhere", handle, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	provider := newFakeProvider()
	resolver := Resolver{Store: database, Registry: provider}
	provider.namespaces = []string{"one", "two"}
	wantProviderFile(t, resolver, file, "one")
	provider.namespaces = []string{"two", "one"}
	wantProviderFile(t, resolver, file, "two")
}

func TestProviderFileIsReplacedBeforeItsEnd(t *testing.T) {
	for lifetime, want := range map[time.Duration]string{
		-time.Second: "provider-file-2", time.Minute: "provider-file-2", time.Hour: "provider-file-1",
	} {
		database := newDatabase(t)
		file := storeFile(t, database, "content")
		provider := newFakeProvider()
		provider.answer = func(_ context.Context, uploaded *modality.ProviderFileHandle) (*modality.ProviderFileHandle, error) {
			uploaded.ExpiresAt = new(time.Now().Add(lifetime))
			return uploaded, nil
		}
		resolver := Resolver{Store: database, Registry: provider}
		wantProviderFile(t, resolver, file, "provider-file-1")
		provider.answer = nil
		wantProviderFile(t, resolver, file, want)
		wantProviderFile(t, resolver, file, want)
	}
}

// The transport may still hold the file when a server answers early.
func TestUploadThroughARealAdapter(t *testing.T) {
	database := newDatabase(t)
	file := storeFile(t, database, strings.Repeat("content", 1<<17))
	early := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if early {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"file-1","object":"file","bytes":%d,"purpose":"user_data","created_at":1767225600}`, file.Size)
	}))
	defer server.Close()
	client := openai.NewClient(config.ProviderConfig{APIKey: "key", BaseURL: server.URL, Timeout: 10 * time.Second, Retry: config.RetryConfig{MaxAttempts: 1}})
	registry := adapterRegistry{newFakeProvider(), openai.NewFilesAdapter(client)}
	resolver := Resolver{Store: database, Registry: registry}
	for range 10 {
		if _, err := resolve(t.Context(), resolver, file, testModel); err == nil {
			t.Fatal("Resolve() succeeded although the provider refused the file")
		}
	}
	early = false
	wantProviderFile(t, resolver, file, "file-1")
}

type adapterRegistry struct {
	*fakeProvider
	adapter modality.FilesAdapter
}

func (r adapterRegistry) GetFilesAdapter(string) (modality.FilesAdapter, error) {
	return r.adapter, nil
}

func (r adapterRegistry) GetFileCleanupAdapter(string, string) (modality.FilesAdapter, error) {
	return r.adapter, nil
}
