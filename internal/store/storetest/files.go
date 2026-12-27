package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

var fileTests = []test{
	{"InlineFile", testInlineFile},
	{"ListFiles", testListFiles},
	{"Quota", testQuota},
	{"QuotaOfParallelUploads", testQuotaOfParallelUploads},
	{"StagingLimit", testStagingLimit},
	{"BlobUpload", testBlobUpload},
	{"AbandonedUploads", testAbandonedUploads},
	{"StagedFileWithoutTask", testStagedFileWithoutTask},
	{"ExpiredFiles", testExpiredFiles},
	{"DeletedFile", testDeletedFile},
	{"CleanupLease", testCleanupLease},
	{"ParallelCleanup", testParallelCleanup},
	{"CleanupScopes", testCleanupScopes},
	{"BatchLimits", testBatchLimits},
	{"OtherFiles", testOtherFiles},
}

func testInlineFile(t *testing.T, f Fixture) {
	file := f.inlineFile("a", "hello")
	file.Metadata = map[string]string{"source": "test"}
	expiresAt := after(time.Hour)
	file.ExpiresAt = &expiresAt
	f.create(t, file)

	want := file
	want.LifecycleState, want.HasInlineBytes = store.FileLifecycleActive, true
	equal(t, "file", inUTC(f.get(t, file)), want)

	want.InlineBytes = nil
	listed, err := f.Store.ListFiles(t.Context(), store.FileFilter{ProjectID: f.ProjectID})
	must(t, "list files", err)
	if len(listed) != 1 {
		t.Fatalf("listed %d files, want 1", len(listed))
	}
	equal(t, "listed file", inUTC(listed[0]), want)

	f.wantNoFile(t, file, f.OtherProjectID)
}

// get returns a file of the first project with its content.
func (f Fixture) get(t *testing.T, file store.File) store.File {
	t.Helper()
	stored, err := f.Store.GetFileForProject(t.Context(), file.PolarisID, f.ProjectID)
	must(t, "get file", err)
	metadata, err := f.Store.GetFileMetadataForProject(t.Context(), file.PolarisID, f.ProjectID)
	must(t, "get metadata", err)
	want := *stored
	want.InlineBytes = nil
	equal(t, "metadata", *metadata, want)
	equal(t, "file", stored.PolarisID, file.PolarisID)
	return *stored
}

// wantNoFile fails the test if the project can see the file.
func (f Fixture) wantNoFile(t *testing.T, file store.File, projectID string) {
	t.Helper()
	_, err := f.Store.GetFileForProject(t.Context(), file.PolarisID, projectID)
	wantError(t, "get file", err, store.ErrNotFound)
	_, err = f.Store.GetFileMetadataForProject(t.Context(), file.PolarisID, projectID)
	wantError(t, "get metadata", err, store.ErrNotFound)
}

func inUTC(file store.File) store.File {
	file.CreatedAt = file.CreatedAt.UTC()
	if file.ExpiresAt != nil {
		expiresAt := file.ExpiresAt.UTC()
		file.ExpiresAt = &expiresAt
	}
	return file
}

func testListFiles(t *testing.T, f Fixture) {
	picture := f.inlineFile("2", "picture")
	picture.Purpose = modality.FilePurposeVision
	foreign := f.inlineFile("4", "foreign")
	foreign.ProjectID = f.OtherProjectID
	f.create(t, f.inlineFile("1", "one"), picture, f.inlineFile("3", "three"), foreign)
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), f.blobFile("5", 5), after(time.Hour)))

	for _, page := range []struct {
		filter store.FileFilter
		want   []string
	}{
		{store.FileFilter{}, []string{"3", "2", "1"}},
		{store.FileFilter{Limit: 2}, []string{"3", "2"}},
		{store.FileFilter{Limit: 2, AfterID: fileID("2")}, []string{"1"}},
		{store.FileFilter{Purpose: modality.FilePurposeVision}, []string{"2"}},
	} {
		page.filter.ProjectID = f.ProjectID
		listed, err := f.Store.ListFiles(t.Context(), page.filter)
		must(t, "list files", err)
		var names []string
		for _, file := range listed {
			names = append(names, strings.TrimPrefix(file.PolarisID, fileID("")))
		}
		equal(t, "files on page", names, page.want)
	}

	bytes, err := f.Store.SumProjectFileBytes(t.Context(), f.ProjectID)
	must(t, "sum files", err)
	equal(t, "bytes of active files", bytes, int64(len("one"+"picture"+"three")))
	files, err := f.Store.CountProjectFiles(t.Context(), f.ProjectID)
	must(t, "count files", err)
	equal(t, "active files", files, 3)
}

func testQuota(t *testing.T, f Fixture) {
	first := f.inlineFile("first", "1234")
	first.AdmissionLimitBytes, first.AdmissionLimitCount = 4, 1
	f.create(t, first)

	second := f.inlineFile("second", "12")
	second.AdmissionLimitBytes = 5
	err := f.Store.CreateFile(t.Context(), second)
	wantError(t, "exceed byte limit", err, store.ErrFileQuotaExceeded)
	var refusal *store.FileAdmissionError
	if !errors.As(err, &refusal) || refusal.CurrentBytes != 4 || refusal.NextBytes != 6 || refusal.LimitBytes != 5 {
		t.Fatalf("refusal = %+v", refusal)
	}
	second.AdmissionLimitBytes, second.AdmissionLimitCount = 0, 1
	wantError(t, "exceed file limit", f.Store.CreateFile(t.Context(), second), store.ErrFileQuotaExceeded)

	foreign := second
	foreign.PolarisID, foreign.ProjectID = fileID("foreign"), f.OtherProjectID
	f.create(t, foreign)
	f.tombstone(t, first)
	f.create(t, second)

	// A deleted file does not count, even while its object is still there.
	f.tombstone(t, second)
	stored := f.blobFile("stored", 4)
	f.upload(t, stored)
	f.tombstone(t, stored)
	f.create(t, second)

	empty := f.inlineFile("empty", "")
	if err := f.Store.CreateFile(t.Context(), empty); err == nil {
		t.Fatal("an empty file was stored")
	}
	orphan := f.inlineFile("orphan", "x")
	orphan.ProjectID = "00000000-0000-4000-8000-00000000dead"
	wantError(t, "store file in unknown project", f.Store.CreateFile(t.Context(), orphan), store.ErrNotFound)
}

func testQuotaOfParallelUploads(t *testing.T, f Fixture) {
	const limit = 3
	stored := 0
	for _, err := range together(8, func(worker int) error {
		file := f.inlineFile(strconv.Itoa(worker), "content")
		file.AdmissionLimitCount = limit
		return f.Store.CreateFile(t.Context(), file)
	}) {
		if err == nil {
			stored++
		} else {
			wantError(t, "parallel upload", err, store.ErrFileQuotaExceeded)
		}
	}
	equal(t, "stored files", stored, limit)
}

func testStagingLimit(t *testing.T, f Fixture) {
	large, small := f.blobFile("large", store.MaxProjectStagedFileBytes), f.blobFile("small", 1)
	must(t, "begin large upload", f.Store.BeginFileBlobUpload(t.Context(), large, after(time.Hour)))
	wantError(t, "exceed staging limit",
		f.Store.BeginFileBlobUpload(t.Context(), small, after(time.Hour)), store.ErrFileStagingLimitExceeded)

	// Most uploads are aborted because the client is gone.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	must(t, "abort upload", f.Store.AbortFileBlobUpload(cancelled, large.PolarisID, start))
	must(t, "begin small upload", f.Store.BeginFileBlobUpload(t.Context(), small, after(time.Hour)))

	task := f.claimTask(t, start)
	equal(t, "object to delete", task.BlobKey, large.BlobKey)
	equal(t, "bucket", task.BlobNamespace, large.BlobNamespace)
	equal(t, "aborted upload is gone", f.complete(t, task), true)
	wantError(t, "abort again", f.Store.AbortFileBlobUpload(t.Context(), large.PolarisID, start), store.ErrNotFound)

	// Files that have arrived do not count.
	must(t, "commit small upload", f.Store.CommitFileBlobUpload(t.Context(), small.PolarisID, start))
	f.upload(t, f.blobFile("arrived", store.MaxProjectStagedFileBytes))
	must(t, "begin next upload", f.Store.BeginFileBlobUpload(t.Context(), f.blobFile("next", 1), after(time.Hour)))
}

func testBlobUpload(t *testing.T, f Fixture) {
	file := f.blobFile("a", 10)
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), file, after(time.Minute)))
	f.wantNoFile(t, file, f.ProjectID)

	// Another attempt of the same upload has more time.
	must(t, "begin again", f.Store.BeginFileBlobUpload(t.Context(), file, after(time.Hour)))
	abandoned, err := f.Store.TombstoneAbandonedFileUploads(t.Context(), after(time.Minute), 10)
	must(t, "tombstone abandoned uploads", err)
	equal(t, "abandoned uploads", abandoned, 0)
	different := file
	different.Sha256 = digest("other")
	if err := f.Store.BeginFileBlobUpload(t.Context(), different, after(time.Hour)); err == nil {
		t.Fatal("another upload took the file over")
	}
	incomplete := f.blobFile("incomplete", 10)
	incomplete.BlobNamespace = ""
	if err := f.Store.BeginFileBlobUpload(t.Context(), incomplete, after(time.Hour)); err == nil {
		t.Fatal("an upload began that nobody could clean up")
	}

	must(t, "commit upload", f.Store.CommitFileBlobUpload(t.Context(), file.PolarisID, start))
	f.wantNoTask(t, after(24*time.Hour))
	abandoned, err = f.Store.TombstoneAbandonedFileUploads(t.Context(), after(24*time.Hour), 10)
	must(t, "tombstone abandoned uploads", err)
	equal(t, "abandoned uploads after commit", abandoned, 0)
	wantError(t, "commit again", f.Store.CommitFileBlobUpload(t.Context(), file.PolarisID, start), store.ErrFileUploadCleanupBegan)
	wantError(t, "abort after commit", f.Store.AbortFileBlobUpload(t.Context(), file.PolarisID, start), store.ErrNotFound)
	stored := f.get(t, file)
	equal(t, "object", stored.BlobKey, file.BlobKey)
	equal(t, "inline content", stored.HasInlineBytes, false)
}

func testAbandonedUploads(t *testing.T, f Fixture) {
	const uploads = 5
	for index := range uploads {
		file := f.blobFile(strconv.Itoa(index), 10)
		must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), file, after(time.Duration(index)*time.Minute)))
	}
	must(t, "begin upload that takes longer", f.Store.BeginFileBlobUpload(t.Context(), f.blobFile("running", 10), after(2*time.Hour)))
	now := after(time.Hour)
	// A task that ran before the upload is tombstoned would leave a staged file
	// that nothing deletes.
	f.wantNoTask(t, now)
	for _, want := range []int64{2, 2, 1, 0} {
		tombstoned, err := f.Store.TombstoneAbandonedFileUploads(t.Context(), now, 2)
		must(t, "tombstone abandoned uploads", err)
		equal(t, "tombstoned uploads", tombstoned, want)
	}
	wantError(t, "commit abandoned upload", f.Store.CommitFileBlobUpload(t.Context(), fileID("0"), now), store.ErrFileUploadCleanupBegan)
	for range uploads {
		equal(t, "upload is gone", f.complete(t, f.claimTask(t, now)), true)
	}
	equal(t, "remaining files", f.count(t, "files"), 1)
	must(t, "commit the upload that took longer", f.Store.CommitFileBlobUpload(t.Context(), fileID("running"), now))
}

// Earlier versions could finish the cleanup task of an upload before they
// tombstoned it. Such a file took up space for ever.
func testStagedFileWithoutTask(t *testing.T, f Fixture) {
	file := f.blobFile("a", 10)
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), file, after(time.Hour)))
	_, err := f.DB.ExecContext(t.Context(), `UPDATE file_cleanup_tasks SET completed_at = available_at`)
	must(t, "finish cleanup task", err)

	tombstoned, err := f.Store.TombstoneAbandonedFileUploads(t.Context(), start, 10)
	must(t, "tombstone abandoned uploads", err)
	equal(t, "tombstoned uploads", tombstoned, 1)
	task := f.claimTask(t, start)
	equal(t, "object to delete", task.BlobKey, file.BlobKey)
	equal(t, "upload is gone", f.complete(t, task), true)
}

func testExpiredFiles(t *testing.T, f Fixture) {
	expiresAt := []time.Time{after(-2 * time.Hour), after(-time.Hour), start, after(time.Hour)}
	for index := range expiresAt {
		file := f.inlineFile(strconv.Itoa(index), "content")
		file.ExpiresAt = &expiresAt[index]
		f.create(t, file)
	}
	f.create(t, f.inlineFile("permanent", "content"))
	arriving, deleted := f.blobFile("arriving", 10), f.blobFile("deleted", 10)
	arriving.ExpiresAt, deleted.ExpiresAt = &expiresAt[0], &expiresAt[0]
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), arriving, after(time.Hour)))
	f.upload(t, deleted)
	f.tombstone(t, deleted)
	for _, want := range []int64{2, 1, 0} {
		tombstoned, err := f.Store.TombstoneExpiredFiles(t.Context(), start, 2)
		must(t, "tombstone expired files", err)
		equal(t, "tombstoned files", tombstoned, want)
	}
	equal(t, "remaining files", f.count(t, "files"), 4)
}

func testDeletedFile(t *testing.T, f Fixture) {
	inline := f.inlineFile("inline", "content")
	f.create(t, inline)
	f.tombstone(t, inline)
	equal(t, "inline files after deletion", f.count(t, "files"), 0)
	wantError(t, "delete again", f.Store.TombstoneFile(t.Context(), inline.PolarisID, start), store.ErrNotFound)

	file := f.blobFile("blob", 10)
	f.upload(t, file)
	providerExpiresAt := after(48 * time.Hour)
	for _, account := range []string{"one", "two"} {
		handle := f.handle(file, account, "remote_"+account)
		handle.ExpiresAt = &providerExpiresAt
		f.publish(t, handle)
	}
	f.tombstone(t, file)
	f.tombstone(t, file)
	f.wantNoFile(t, file, f.ProjectID)

	var targets []string
	for remaining := 2; remaining >= 0; remaining-- {
		task := f.claimTask(t, start)
		equal(t, "file of task", task.PolarisID, file.PolarisID)
		equal(t, "project of task", task.ProjectID, f.ProjectID)
		equal(t, "organization of task", task.OrganizationID, f.OrganizationID)
		if task.Kind == store.FileCleanupProvider && (task.ProviderExpiresAt == nil || !task.ProviderExpiresAt.Equal(providerExpiresAt)) {
			t.Fatalf("provider file expires at %v, want %v", task.ProviderExpiresAt, providerExpiresAt)
		}
		targets = append(targets, task.BlobNamespace+task.BlobKey+task.ProviderCleanupScope+task.ProviderFileID)
		equal(t, "file is gone", f.complete(t, task), remaining == 0)
		_, err := f.Store.CompleteFileCleanupTask(t.Context(), task.ID, task.LeaseToken, start)
		wantError(t, "complete again", err, store.ErrFileCleanupLeaseLost)
		wantError(t, "retry a finished task",
			f.Store.RetryFileCleanupTask(t.Context(), task.ID, task.LeaseToken, start, "late"), store.ErrFileCleanupLeaseLost)
	}
	slices.Sort(targets)
	equal(t, "deleted objects", targets, []string{"bucketblobs/blob", "scope_oneremote_one", "scope_tworemote_two"})
	equal(t, "remaining files", f.count(t, "files"), 0)
}

func testCleanupLease(t *testing.T, f Fixture) {
	f.upload(t, f.blobFile("other", 10))
	file := f.blobFile("a", 10)
	f.upload(t, file)
	f.tombstone(t, file)
	first := f.claimTask(t, start)
	if first.PolarisID != file.PolarisID || first.AttemptCount != 1 || first.LeaseExpiresAt == nil || !first.LeaseExpiresAt.Equal(after(time.Minute)) {
		t.Fatalf("first lease = %+v", first)
	}
	f.wantNoTask(t, after(30*time.Second))

	second := f.claimTask(t, after(time.Minute))
	equal(t, "task", second.ID, first.ID)
	equal(t, "attempt", second.AttemptCount, 2)
	_, err := f.Store.CompleteFileCleanupTask(t.Context(), first.ID, first.LeaseToken, start)
	wantError(t, "complete with lost lease", err, store.ErrFileCleanupLeaseLost)
	wantError(t, "retry with lost lease",
		f.Store.RetryFileCleanupTask(t.Context(), first.ID, first.LeaseToken, start, "late"), store.ErrFileCleanupLeaseLost)

	reason := "bucket\x00 refused \xff " + strings.Repeat("x", 300)
	must(t, "retry", f.Store.RetryFileCleanupTask(t.Context(), second.ID, second.LeaseToken, after(time.Hour), reason))
	f.wantNoTask(t, after(59*time.Minute))
	third := f.claimTask(t, after(time.Hour))
	if !strings.HasPrefix(third.LastError, "bucket refused") || len([]rune(third.LastError)) != 256 {
		t.Fatalf("last error = %q", third.LastError)
	}
	equal(t, "file is gone", f.complete(t, third), true)
	_, err = f.Store.CompleteFileCleanupTask(t.Context(), third.ID, third.LeaseToken, start)
	wantError(t, "complete again", err, store.ErrFileCleanupLeaseLost)
}

// Every file has two tasks, so that two workers often finish the last ones of a
// file at the same time.
func testParallelCleanup(t *testing.T, f Fixture) {
	const files, workers = 12, 4
	for index := range files {
		file := f.blobFile(strconv.Itoa(index), 10)
		f.upload(t, file)
		f.publish(t, f.handle(file, "account", "remote_"+file.PolarisID))
		f.tombstone(t, file)
	}
	completed, purged := make([]int, workers), make([]int, workers)
	for _, err := range together(workers, func(worker int) error {
		for {
			task, err := f.Store.ClaimFileCleanupTask(t.Context(), start, time.Minute)
			if err != nil || task == nil {
				return err
			}
			gone, err := f.Store.CompleteFileCleanupTask(t.Context(), task.ID, task.LeaseToken, start)
			if err != nil {
				return err
			}
			completed[worker]++
			if gone {
				purged[worker]++
			}
		}
	}) {
		must(t, "clean up", err)
	}
	equal(t, "completed tasks", sum(completed), 2*files)
	equal(t, "purged files", sum(purged), files)
	equal(t, "remaining files", f.count(t, "files"), 0)
}

func sum(values []int) (total int) {
	for _, value := range values {
		total += value
	}
	return total
}

func testCleanupScopes(t *testing.T, f Fixture) {
	f.create(t, f.inlineFile("inline", "content"))
	active := f.blobFile("active", 10)
	active.BlobNamespace = "active"
	f.upload(t, active)
	staged := f.blobFile("staged", 10)
	staged.BlobNamespace = "staged"
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), staged, after(time.Hour)))
	deleted := f.blobFile("deleted", 10)
	deleted.BlobNamespace = "deleted"
	f.upload(t, deleted)

	expiresAt := after(time.Hour)
	expiring := f.handle(active, "expiring", "remote_expiring")
	expiring.ExpiresAt = &expiresAt
	f.publish(t, expiring)
	f.publish(t, f.handle(active, "live", "remote_live"))
	orphan := f.handle(deleted, "deleted", "remote_deleted")
	orphan.ExpiresAt = &expiresAt
	f.publish(t, orphan)
	must(t, "claim provider upload", f.Store.ClaimFileProviderMaterialization(t.Context(),
		f.claim(active, "uploading", "claim_uploading", time.Hour), start))
	f.tombstone(t, deleted)

	blob := func(scope string) store.FileCleanupScope {
		return store.FileCleanupScope{Kind: store.FileCleanupBlob, Scope: scope}
	}
	provider := func(account string) store.FileCleanupScope {
		return store.FileCleanupScope{Kind: store.FileCleanupProvider, Provider: "openai", Scope: "scope_" + account}
	}
	scopes, err := f.Store.ListFileCleanupScopes(t.Context(), start)
	must(t, "list scopes", err)
	equal(t, "scopes", scopes, []store.FileCleanupScope{
		blob("active"), blob("deleted"), blob("staged"),
		provider("deleted"), provider("expiring"), provider("live"), provider("uploading"),
	})
	// Expired provider files and crashed uploads leave nothing that an old
	// credential could delete.
	scopes, err = f.Store.ListFileCleanupScopes(t.Context(), expiresAt)
	must(t, "list scopes later", err)
	equal(t, "scopes later", scopes, []store.FileCleanupScope{blob("active"), blob("deleted"), blob("staged"), provider("live")})

	// The object of the deleted file is gone, its copy at the provider is not.
	for range 2 {
		if task := f.claimTask(t, start); task.Kind == store.FileCleanupBlob {
			equal(t, "file is gone", f.complete(t, task), false)
		}
	}
	scopes, err = f.Store.ListFileCleanupScopes(t.Context(), start)
	must(t, "list scopes without the object", err)
	equal(t, "scopes without the object", scopes, []store.FileCleanupScope{
		blob("active"), blob("staged"),
		provider("deleted"), provider("expiring"), provider("live"), provider("uploading"),
	})
}

// The whole life of one file leaves the others as they are, whatever is happening to them.
func testOtherFiles(t *testing.T, f Fixture) {
	foreign := f.inlineFile("foreign", "content")
	foreign.ProjectID = f.OtherProjectID
	f.create(t, f.inlineFile("inline", "content"), foreign)
	busy, deleted := f.blobFile("busy", 10), f.blobFile("deleted", 10)
	for _, file := range []store.File{busy, deleted} {
		f.upload(t, file)
		f.publish(t, f.handle(file, "main", "remote_"+file.PolarisID))
		f.publish(t, f.handle(file, "old", "old_"+file.PolarisID))
	}
	f.claimProvider(t, f.claim(busy, "second", "busy", time.Hour), start)
	f.tombstone(t, deleted)
	for range 3 {
		f.claimTask(t, start)
	}
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), f.blobFile("staged", 10), after(time.Hour)))
	f.claimUpload(t, f.uploadClaim("another key", "content", "staged", start), store.FileUploadClaimAcquired)
	sameKey := f.uploadClaim("key", "content", "foreign", start)
	sameKey.ProjectID = f.OtherProjectID
	f.claimUpload(t, sameKey, store.FileUploadClaimAcquired)

	file := f.blobFile("mine", 10)
	before := f.rowsOfOthers(t, file)
	unchanged := func(after string) {
		t.Helper()
		equal(t, "other files after the "+after, f.rowsOfOthers(t, file), before)
	}

	claim := f.uploadClaim("key", "content", "mine", start)
	owner := f.claimUpload(t, claim, store.FileUploadClaimAcquired)
	must(t, "release upload", f.Store.ReleaseFileUpload(t.Context(), claim.ProjectID, claim.Key, claim.InputHash, claim.PolarisID, owner.LeaseToken))
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), file, after(time.Hour)))
	must(t, "abort upload", f.Store.AbortFileBlobUpload(t.Context(), file.PolarisID, start))
	equal(t, "aborted upload is gone", f.complete(t, f.claimTask(t, start)), true)
	unchanged("aborted upload")

	owner = f.claimUpload(t, claim, store.FileUploadClaimAcquired)
	must(t, "renew upload", f.Store.RenewFileUpload(t.Context(), claim.ProjectID, claim.Key, claim.InputHash, claim.PolarisID, owner.LeaseToken, after(time.Hour)))
	f.upload(t, file)
	must(t, "complete upload", f.completeUpload(t, claim, owner.LeaseToken))
	unchanged("upload")
	f.get(t, file)

	f.publish(t, f.handle(file, "main", "remote"))
	f.claimProvider(t, f.claim(file, "second", "first try", time.Minute), start)
	must(t, "renew", f.Store.RenewFileProviderMaterialization(t.Context(), "first try", file.PolarisID, "namespace_second", after(time.Hour)))
	must(t, "release", f.Store.ReleaseFileProviderMaterialization(t.Context(), "first try", file.PolarisID, "namespace_second"))
	f.claimProvider(t, f.claim(file, "second", "second try", time.Minute), start)
	must(t, "abandon", f.Store.AbandonFileProviderMaterialization(t.Context(), "second try", f.handle(file, "second", "abandoned"), start))
	f.claimProvider(t, f.claim(file, "third", "crashed", time.Minute), start)
	if reaped, err := f.Store.ReapFileProviderMaterializations(t.Context(), after(time.Minute), 10); err != nil || len(reaped) != 1 {
		t.Fatalf("reaped %d uploads, %v, want 1", len(reaped), err)
	}
	unchanged("uploads to providers")

	task := f.claimTask(t, start)
	must(t, "retry", f.Store.RetryFileCleanupTask(t.Context(), task.ID, task.LeaseToken, start, "again"))
	f.tombstone(t, file)
	equal(t, "file is gone", f.complete(t, f.claimTask(t, start)), false)
	equal(t, "file is gone", f.complete(t, f.claimTask(t, start)), false)
	equal(t, "file is gone", f.complete(t, f.claimTask(t, start)), true)
	unchanged("deletion")

	expiresAt := start
	file.ExpiresAt = &expiresAt
	f.upload(t, file)
	if expired, err := f.Store.TombstoneExpiredFiles(t.Context(), start, 10); err != nil || expired != 1 {
		t.Fatalf("%d files have expired, %v, want 1", expired, err)
	}
	unchanged("expiry")
}

// rowsOfOthers returns everything that is stored about other files.
func (f Fixture) rowsOfOthers(t *testing.T, file store.File) []string {
	t.Helper()
	var found []string
	for _, table := range []string{
		"files", "file_cleanup_tasks", "file_provider_handles", "file_provider_materialization_claims", "file_upload_claims",
	} {
		rows, err := f.DB.QueryContext(t.Context(), `SELECT * FROM `+table+` WHERE polaris_id <> '`+file.PolarisID+`'`)
		must(t, "read "+table, err)
		columns, err := rows.Columns()
		must(t, "read columns of "+table, err)
		for rows.Next() {
			values, targets := make([]any, len(columns)), make([]any, len(columns))
			for index := range values {
				targets[index] = &values[index]
			}
			must(t, "read "+table, rows.Scan(targets...))
			row := table
			for index, column := range columns {
				row += fmt.Sprintf(" %s=%v", column, values[index])
			}
			found = append(found, row)
		}
		must(t, "read "+table, errors.Join(rows.Err(), rows.Close()))
	}
	slices.Sort(found)
	return found
}

func testBatchLimits(t *testing.T, f Fixture) {
	for name, call := range map[string]func(limit int) error{
		"PurgeRequestLogs": func(limit int) error {
			_, err := f.Store.PurgeRequestLogs(t.Context(), start, limit)
			return err
		},
		"PurgeAuditEvents": func(limit int) error {
			_, err := f.Store.PurgeAuditEvents(t.Context(), start, limit)
			return err
		},
		"PurgeFileUploadClaims": func(limit int) error {
			_, err := f.Store.PurgeFileUploadClaims(t.Context(), start, limit)
			return err
		},
		"TombstoneExpiredFiles": func(limit int) error {
			_, err := f.Store.TombstoneExpiredFiles(t.Context(), start, limit)
			return err
		},
		"TombstoneAbandonedFileUploads": func(limit int) error {
			_, err := f.Store.TombstoneAbandonedFileUploads(t.Context(), start, limit)
			return err
		},
		"ReapFileProviderMaterializations": func(limit int) error {
			_, err := f.Store.ReapFileProviderMaterializations(t.Context(), start, limit)
			return err
		},
		"RetireFileProviderHandles": func(limit int) error {
			_, err := f.Store.RetireFileProviderHandles(t.Context(), "openai", "scope", start, time.Hour, time.Hour, limit)
			return err
		},
	} {
		must(t, name+" with the largest batch", call(store.MaxPurgeBatch))
		for _, limit := range []int{-1, 0, store.MaxPurgeBatch + 1} {
			if call(limit) == nil {
				t.Errorf("%s accepted a batch of %d", name, limit)
			}
		}
	}
}
