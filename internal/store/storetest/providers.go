package storetest

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

var providerTests = []test{
	{"ProviderUpload", testProviderUpload},
	{"ProviderUploadTakeover", testProviderUploadTakeover},
	{"ProviderUploadsInParallel", testProviderUploadsInParallel},
	{"ProviderUploadOfDeletedFile", testProviderUploadOfDeletedFile},
	{"ProviderUploadWithoutResult", testProviderUploadWithoutResult},
	{"ProviderUploadOfAnotherAccount", testProviderUploadOfAnotherAccount},
	{"CrashedProviderUpload", testCrashedProviderUpload},
	{"CrashedProviderUploadsInBatches", testCrashedProviderUploadsInBatches},
	{"ExpiredProviderFile", testExpiredProviderFile},
	{"RetiredProviderFile", testRetiredProviderFile},
	{"RetiredProviderFilesInBatches", testRetiredProviderFilesInBatches},
	{"AbandonedProviderFile", testAbandonedProviderFile},
}

// claim is the claim on an upload to an account of the provider.
func (f Fixture) claim(file store.File, account, claimID string, lease time.Duration) store.FileProviderMaterializationClaim {
	return store.FileProviderMaterializationClaim{
		ClaimID: claimID, PolarisID: file.PolarisID, Provider: "openai", Namespace: "namespace_" + account,
		CleanupScope: "scope_" + account, ModelID: "openai/model", Operation: "file_materialize",
		Purpose: file.Purpose, CreatedAt: start, LeaseExpiresAt: after(lease),
	}
}

// handle is what an upload to an account of the provider returns.
func (f Fixture) handle(file store.File, account, providerFileID string) store.FileProviderHandle {
	return store.FileProviderHandle{
		PolarisID: file.PolarisID, Provider: "openai", Namespace: "namespace_" + account,
		CleanupScope: "scope_" + account, ModelID: "openai/model", Operation: "file_materialize",
		ProviderFileID: providerFileID, Purpose: file.Purpose, SizeBytes: file.Size, MimeType: file.MimeType, CreatedAt: start,
	}
}

func (f Fixture) claimProvider(t *testing.T, claim store.FileProviderMaterializationClaim, now time.Time) {
	t.Helper()
	must(t, "claim provider upload", f.Store.ClaimFileProviderMaterialization(t.Context(), claim, now))
}

// wantBusy expects that somebody else uploads the file, or has uploaded it.
func (f Fixture) wantBusy(t *testing.T, claim store.FileProviderMaterializationClaim, now time.Time) {
	t.Helper()
	wantError(t, "claim provider upload", f.Store.ClaimFileProviderMaterialization(t.Context(), claim, now), store.ErrFileMaterializationInProgress)
}

func (f Fixture) commit(t *testing.T, claimID string, handle store.FileProviderHandle, now time.Time) store.FileProviderMaterializationResult {
	t.Helper()
	result, err := f.Store.CommitFileProviderMaterialization(t.Context(), claimID, handle, now)
	must(t, "commit provider file", err)
	return result
}

// publish uploads a file to the provider.
func (f Fixture) publish(t *testing.T, handle store.FileProviderHandle) {
	t.Helper()
	claimID := "publish_" + handle.ProviderFileID
	file := store.File{PolarisID: handle.PolarisID, Purpose: handle.Purpose}
	claim := f.claim(file, handle.Namespace[len("namespace_"):], claimID, time.Hour)
	claim.Provider, claim.CleanupScope = handle.Provider, handle.CleanupScope
	f.claimProvider(t, claim, start)
	equal(t, "published", f.commit(t, claimID, handle, start).CandidateWon, true)
}

// liveFiles returns the provider files that requests use.
func (f Fixture) liveFiles(t *testing.T, file store.File, now time.Time) []string {
	t.Helper()
	handles, err := f.Store.ListFileProviderHandles(t.Context(), file.PolarisID)
	must(t, "list provider handles", err)
	var live []string
	for _, handle := range handles {
		if handle.RetiredAt != nil {
			t.Fatalf("a retired file is listed: %+v", handle)
		}
		if handle.Live(now) {
			live = append(live, handle.ProviderFileID)
		}
	}
	slices.Sort(live)
	return live
}

func testProviderUpload(t *testing.T, f Fixture) {
	file := f.inlineFile("a", "content")
	f.create(t, file)
	claim := f.claim(file, "main", "claim", time.Minute)
	f.claimProvider(t, claim, start)
	f.claimProvider(t, claim, start)
	f.wantBusy(t, f.claim(file, "main", "other", time.Hour), start)
	f.claimProvider(t, f.claim(file, "second", "other", time.Hour), start)

	renew := f.Store.RenewFileProviderMaterialization
	must(t, "renew", renew(t.Context(), claim.ClaimID, file.PolarisID, claim.Namespace, after(time.Hour)))
	f.wantBusy(t, f.claim(file, "main", "late", 2*time.Hour), after(2*time.Minute))
	wantError(t, "renew unknown claim",
		renew(t.Context(), "unknown", file.PolarisID, claim.Namespace, after(time.Hour)), store.ErrFileMaterializationClaimLost)

	expiresAt := after(48 * time.Hour)
	uploaded := f.handle(file, "main", "remote")
	uploaded.ExpiresAt = &expiresAt
	// The second commit stands for a retry after a lost answer.
	for range 2 {
		result := f.commit(t, claim.ClaimID, uploaded, start)
		if !result.CandidateWon || result.Winner == nil || result.Winner.ProviderFileID != "remote" {
			t.Fatalf("commit = %+v", result)
		}
	}
	f.wantBusy(t, f.claim(file, "main", "late", 2*time.Hour), start)
	f.wantNoTask(t, after(time.Hour))

	handles, err := f.Store.ListFileProviderHandles(t.Context(), file.PolarisID)
	must(t, "list provider handles", err)
	if len(handles) != 1 || handles[0].ExpiresAt == nil {
		t.Fatalf("handles = %+v", handles)
	}
	handles[0].CreatedAt = handles[0].CreatedAt.UTC()
	*handles[0].ExpiresAt = handles[0].ExpiresAt.UTC()
	equal(t, "handle", handles[0], uploaded)

	unknown := f.claim(f.inlineFile("unknown", "content"), "main", "unknown", time.Hour)
	wantError(t, "claim unknown file", f.Store.ClaimFileProviderMaterialization(t.Context(), unknown, start), store.ErrNotFound)
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), f.blobFile("staged", 10), after(time.Hour)))
	staged := f.claim(f.blobFile("staged", 10), "main", "staged", time.Hour)
	wantError(t, "claim staged file", f.Store.ClaimFileProviderMaterialization(t.Context(), staged, start), store.ErrNotFound)
}

func testProviderUploadTakeover(t *testing.T, f Fixture) {
	file := f.inlineFile("a", "content")
	f.create(t, file)
	// The copy of another file must never be taken for one of this file.
	for _, name := range []string{"0", "b"} {
		neighbour := f.inlineFile(name, "content")
		f.create(t, neighbour)
		f.publish(t, f.handle(neighbour, "main", "remote_"+name))
	}
	f.claimProvider(t, f.claim(file, "main", "slow", time.Minute), start)
	f.claimProvider(t, f.claim(file, "main", "fast", time.Hour), after(time.Minute))
	wantError(t, "renew after takeover",
		f.Store.RenewFileProviderMaterialization(t.Context(), "slow", file.PolarisID, "namespace_main", after(time.Hour)),
		store.ErrFileMaterializationClaimLost)

	late := f.commit(t, "slow", f.handle(file, "main", "remote_slow"), after(time.Minute))
	if late.CandidateWon || late.Winner != nil {
		t.Fatalf("late commit = %+v", late)
	}
	f.commit(t, "fast", f.handle(file, "main", "remote_fast"), after(time.Minute))
	late = f.commit(t, "slow", f.handle(file, "main", "remote_slow"), after(time.Minute))
	if late.CandidateWon || late.Winner == nil || late.Winner.ProviderFileID != "remote_fast" {
		t.Fatalf("repeated late commit = %+v", late)
	}
	task := f.claimTask(t, after(time.Minute))
	equal(t, "file to delete", task.ProviderFileID, "remote_slow")
	equal(t, "account", task.ProviderCleanupScope, "scope_main")
	equal(t, "file is gone", f.complete(t, task), false)
	f.wantNoTask(t, after(time.Minute))
	equal(t, "live files", f.liveFiles(t, file, start), []string{"remote_fast"})
}

func testProviderUploadsInParallel(t *testing.T, f Fixture) {
	file := f.inlineFile("a", "content")
	f.create(t, file)
	const workers = 6
	won := make([]bool, workers)
	for _, err := range together(workers, func(worker int) error {
		name := strconv.Itoa(worker)
		// A worker may lose the claim or not get one. It has uploaded the file anyway.
		_ = f.Store.ClaimFileProviderMaterialization(t.Context(), f.claim(file, "main", name, time.Minute), start)
		result, err := f.Store.CommitFileProviderMaterialization(t.Context(), name, f.handle(file, "main", "remote_"+name), start)
		won[worker] = result.CandidateWon
		return err
	}) {
		must(t, "upload", err)
	}
	live := f.liveFiles(t, file, start)
	if len(live) != 1 || !won[live[0][len("remote_")]-'0'] {
		t.Fatalf("live files = %v, winners = %v", live, won)
	}
	equal(t, "files to delete", f.count(t, "file_cleanup_tasks"), workers-1)
}

func testProviderUploadOfDeletedFile(t *testing.T, f Fixture) {
	file := f.inlineFile("a", "content")
	f.create(t, file)
	f.claimProvider(t, f.claim(file, "main", "claim", time.Minute), start)
	f.tombstone(t, file)
	equal(t, "files during the upload", f.count(t, "files"), 1)

	result := f.commit(t, "claim", f.handle(file, "main", "remote"), start)
	if result.CandidateWon || result.Winner != nil {
		t.Fatalf("commit after deletion = %+v", result)
	}
	task := f.claimTask(t, start)
	equal(t, "file to delete", task.ProviderFileID, "remote")
	equal(t, "file is gone", f.complete(t, task), true)
	_, err := f.Store.CommitFileProviderMaterialization(t.Context(), "claim", f.handle(file, "main", "remote"), start)
	wantError(t, "commit after the file is gone", err, store.ErrNotFound)
}

func testProviderUploadWithoutResult(t *testing.T, f Fixture) {
	file := f.inlineFile("a", "content")
	f.create(t, file)
	f.claimProvider(t, f.claim(file, "main", "first", time.Minute), start)
	release := func(claimID string) error {
		return f.Store.ReleaseFileProviderMaterialization(t.Context(), claimID, file.PolarisID, "namespace_main")
	}
	must(t, "release", release("first"))
	wantError(t, "release again", release("first"), store.ErrFileMaterializationClaimLost)

	f.claimProvider(t, f.claim(file, "main", "second", time.Minute), start)
	f.tombstone(t, file)
	must(t, "release after deletion", release("second"))
	equal(t, "remaining files", f.count(t, "files"), 0)
	wantError(t, "release when the file is gone", release("second"), store.ErrNotFound)
}

func testProviderUploadOfAnotherAccount(t *testing.T, f Fixture) {
	file := f.inlineFile("a", "content")
	f.create(t, file)
	f.claimProvider(t, f.claim(file, "main", "claim", time.Minute), start)
	wrong := f.handle(file, "main", "remote")
	wrong.CleanupScope = "scope_other"
	if _, err := f.Store.CommitFileProviderMaterialization(t.Context(), "claim", wrong, start); err == nil {
		t.Fatal("a file of another account was committed")
	}
	incomplete := f.handle(file, "main", "")
	if _, err := f.Store.CommitFileProviderMaterialization(t.Context(), "claim", incomplete, start); err == nil {
		t.Fatal("a file without ID was committed")
	}
	equal(t, "commit with the right account", f.commit(t, "claim", f.handle(file, "main", "remote"), start).CandidateWon, true)
}

func testCrashedProviderUpload(t *testing.T, f Fixture) {
	deleted, active := f.inlineFile("deleted", "content"), f.inlineFile("active", "content")
	f.create(t, deleted, active)
	f.claimProvider(t, f.claim(deleted, "main", "crashed_deleted", time.Minute), start)
	f.claimProvider(t, f.claim(active, "main", "crashed_active", time.Minute), start)
	f.claimProvider(t, f.claim(active, "second", "running", time.Hour), start)
	f.tombstone(t, deleted)

	for _, sweep := range []struct {
		now  time.Time
		want []string
	}{
		{after(time.Minute - time.Second), nil},
		{after(time.Minute), []string{"crashed_active", "crashed_deleted"}},
		{after(time.Minute), nil},
	} {
		reaped, err := f.Store.ReapFileProviderMaterializations(t.Context(), sweep.now, 10)
		must(t, "reap crashed uploads", err)
		var claims []string
		for _, claim := range reaped {
			equal(t, "account", claim.CleanupScope, "scope_main")
			claims = append(claims, claim.ClaimID)
		}
		slices.Sort(claims)
		equal(t, "reaped claims", claims, sweep.want)
	}
	equal(t, "remaining files", f.count(t, "files"), 1)
	f.claimProvider(t, f.claim(active, "main", "next", time.Hour), after(time.Minute))
	f.wantBusy(t, f.claim(active, "second", "next", 2*time.Hour), after(time.Minute))
}

// Files without a crashed upload take up no space in a batch.
func testCrashedProviderUploadsInBatches(t *testing.T, f Fixture) {
	for index, name := range []string{"unused", "unused too", "running", "running too", "crashed", "crashed too"} {
		file := f.inlineFile(name, "content")
		f.create(t, file)
		switch index / 2 {
		case 1:
			f.claimProvider(t, f.claim(file, "main", name, time.Hour), start)
		case 2:
			f.claimProvider(t, f.claim(file, "main", name, time.Minute), start)
		}
	}
	for _, want := range []int{1, 1, 0} {
		reaped, err := f.Store.ReapFileProviderMaterializations(t.Context(), after(time.Minute), 1)
		must(t, "reap crashed uploads", err)
		equal(t, "reaped uploads", len(reaped), want)
	}
	equal(t, "running uploads", f.count(t, "file_provider_materialization_claims"), 2)
}

func testExpiredProviderFile(t *testing.T, f Fixture) {
	file := f.inlineFile("a", "content")
	f.create(t, file)
	expiresAt := after(time.Hour)
	expiring := f.handle(file, "main", "remote_old")
	expiring.ExpiresAt = &expiresAt
	f.publish(t, expiring)

	// It is replaced while requests that refer to it can still use it.
	renewal := expiresAt.Add(-store.ProviderFileReserve)
	f.wantBusy(t, f.claim(file, "main", "next", 2*time.Hour), renewal.Add(-time.Second))
	equal(t, "live files", f.liveFiles(t, file, renewal.Add(-time.Second)), []string{"remote_old"})
	f.claimProvider(t, f.claim(file, "main", "next", 2*time.Hour), renewal)
	equal(t, "replaced", f.commit(t, "next", f.handle(file, "main", "remote_new"), renewal).CandidateWon, true)
	equal(t, "live files", f.liveFiles(t, file, renewal), []string{"remote_new"})
	f.wantNoTask(t, after(24*time.Hour))
}

// The account "old" belongs to a connection that was replaced.
func testRetiredProviderFile(t *testing.T, f Fixture) {
	file, fresh := f.inlineFile("a", "content"), f.inlineFile("b", "content")
	f.create(t, file)
	f.create(t, fresh)
	expiresAt := after(48 * time.Hour)
	old := f.handle(file, "old", "remote_old")
	old.ExpiresAt = &expiresAt
	f.publish(t, old)
	f.publish(t, f.handle(file, "main", "remote_main"))
	recent := f.handle(fresh, "old", "remote_recent")
	recent.CreatedAt = after(2 * time.Hour)
	f.publish(t, recent)
	// The same account has a recent copy of the first file, too, for another model.
	recent = f.handle(file, "another model", "remote_another_model")
	recent.CleanupScope, recent.CreatedAt = old.CleanupScope, after(2*time.Hour)
	f.publish(t, recent)
	foreign := f.handle(file, "another provider", "remote_another_provider")
	foreign.CleanupScope, foreign.Provider = old.CleanupScope, "anthropic"
	f.publish(t, foreign)

	now := after(25 * time.Hour)
	retire := func(provider, scope string, limit int) int64 {
		t.Helper()
		retired, err := f.Store.RetireFileProviderHandles(t.Context(), provider, scope, now, 24*time.Hour, time.Hour, limit)
		must(t, "retire", err)
		return retired
	}
	equal(t, "files of another provider", retire("google", "scope_old", 10), 0)
	equal(t, "files of another account", retire("openai", "scope_other", 10), 0)
	equal(t, "outdated files", retire("openai", "scope_old", 10), 1)
	equal(t, "outdated files left", retire("openai", "scope_old", 10), 0)
	equal(t, "live files", f.liveFiles(t, file, now), []string{"remote_another_model", "remote_another_provider", "remote_main"})
	equal(t, "recent files", f.liveFiles(t, fresh, now), []string{"remote_recent"})

	// Requests that already have the ID can go on using the file until then.
	f.wantNoTask(t, after(26*time.Hour-time.Second))
	task := f.claimTask(t, after(26*time.Hour))
	equal(t, "file to delete", task.ProviderFileID, "remote_old")
	if task.ProviderExpiresAt == nil || !task.ProviderExpiresAt.Equal(expiresAt) {
		t.Fatalf("provider file expires at %v, want %v", task.ProviderExpiresAt, expiresAt)
	}
	f.wantNoTask(t, after(26*time.Hour))

	// Some providers return the same ID for the same content. The ID must not come
	// back into use while its deletion is scheduled.
	f.claimProvider(t, f.claim(file, "old", "again", 48*time.Hour), now)
	if result := f.commit(t, "again", old, now); result.CandidateWon || result.Winner != nil {
		t.Fatalf("commit of a retired file = %+v", result)
	}
	equal(t, "file is gone", f.complete(t, task), false)
	equal(t, "handles", f.count(t, "file_provider_handles"), 4)
}

func testRetiredProviderFilesInBatches(t *testing.T, f Fixture) {
	for index := range 5 {
		file := f.inlineFile(strconv.Itoa(index), "content")
		f.create(t, file)
		f.publish(t, f.handle(file, "old", "remote_"+file.PolarisID))
	}
	now := after(time.Hour)
	for _, want := range []int64{2, 2, 1, 0} {
		retired, err := f.Store.RetireFileProviderHandles(t.Context(), "openai", "scope_old", now, time.Minute, 0, 2)
		must(t, "retire", err)
		equal(t, "retired files", retired, want)
	}
	for range 5 {
		f.complete(t, f.claimTask(t, now))
	}
	equal(t, "handles", f.count(t, "file_provider_handles"), 0)
}

func testAbandonedProviderFile(t *testing.T, f Fixture) {
	file := f.inlineFile("a", "content")
	f.create(t, file)
	f.claimProvider(t, f.claim(file, "main", "claim", time.Hour), start)
	for range 2 {
		must(t, "abandon", f.Store.AbandonFileProviderMaterialization(t.Context(), "claim", f.handle(file, "main", "remote"), start))
	}
	task := f.claimTask(t, start)
	equal(t, "file to delete", task.ProviderFileID, "remote")
	f.wantNoTask(t, start)
	f.claimProvider(t, f.claim(file, "main", "next", time.Hour), start)

	// The commit succeeded, but its answer got lost.
	f.commit(t, "next", f.handle(file, "main", "remote_next"), start)
	must(t, "abandon published file", f.Store.AbandonFileProviderMaterialization(t.Context(), "next", f.handle(file, "main", "remote_next"), start))
	equal(t, "live files", f.liveFiles(t, file, start), []string{"remote_next"})
	f.wantNoTask(t, start)
}
