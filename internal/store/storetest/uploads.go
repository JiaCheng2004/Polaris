package storetest

import (
	"strconv"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

var uploadClaimTests = []test{
	{"UploadClaim", testUploadClaim},
	{"UploadClaimOfDeletedFile", testUploadClaimOfDeletedFile},
	{"UploadClaimOfAbortedUpload", testUploadClaimOfAbortedUpload},
	{"UploadClaimTakeover", testUploadClaimTakeover},
	{"UploadClaimExpiry", testUploadClaimExpiry},
	{"ParallelUploadClaims", testParallelUploadClaims},
}

// uploadClaim is a claim that starts at now, with a lease of a minute.
func (f Fixture) uploadClaim(key, input, file string, now time.Time) store.FileUploadClaim {
	return store.FileUploadClaim{
		ProjectID: f.ProjectID, Key: key, InputHash: digest(input), PolarisID: fileID(file),
		LeaseExpiresAt: now.Add(time.Minute), ExpiresAt: now.Add(24 * time.Hour),
	}
}

func (f Fixture) claimUpload(t *testing.T, claim store.FileUploadClaim, want store.FileUploadClaimOutcome) store.FileUploadClaimResult {
	t.Helper()
	result, err := f.Store.ClaimFileUpload(t.Context(), claim, claim.LeaseExpiresAt.Add(-time.Minute))
	must(t, "claim upload", err)
	equal(t, "outcome", result.Outcome, want)
	return result
}

func (f Fixture) completeUpload(t *testing.T, claim store.FileUploadClaim, token int64) error {
	return f.Store.CompleteFileUpload(t.Context(), claim.ProjectID, claim.Key, claim.InputHash, claim.PolarisID, token, start)
}

func testUploadClaim(t *testing.T, f Fixture) {
	f.create(t, f.inlineFile("another file", "content"))
	claim := f.uploadClaim("key", "content", "a", start)
	owner := f.claimUpload(t, claim, store.FileUploadClaimAcquired)
	equal(t, "file of the owner", owner.PolarisID, claim.PolarisID)

	retry := f.uploadClaim("key", "content", "b", start)
	equal(t, "file in progress", f.claimUpload(t, retry, store.FileUploadClaimInProgress).PolarisID, claim.PolarisID)
	conflict := f.uploadClaim("key", "other", "b", start)
	f.claimUpload(t, conflict, store.FileUploadClaimConflict)
	foreign := f.uploadClaim("key", "other", "c", start)
	foreign.ProjectID = f.OtherProjectID
	f.claimUpload(t, foreign, store.FileUploadClaimAcquired)

	wantError(t, "complete without file", f.completeUpload(t, claim, owner.LeaseToken), store.ErrNotFound)
	f.create(t, f.inlineFile("a", "content"))
	equal(t, "file before completion", f.claimUpload(t, retry, store.FileUploadClaimReplay).PolarisID, claim.PolarisID)
	must(t, "complete", f.completeUpload(t, claim, owner.LeaseToken))
	wantError(t, "renew after completion", f.Store.RenewFileUpload(t.Context(), claim.ProjectID, claim.Key, claim.InputHash,
		claim.PolarisID, owner.LeaseToken, after(time.Hour)), store.ErrNotFound)
	later := f.uploadClaim("key", "content", "b", after(time.Hour))
	equal(t, "file after completion", f.claimUpload(t, later, store.FileUploadClaimReplay).PolarisID, claim.PolarisID)
	f.claimUpload(t, conflict, store.FileUploadClaimConflict)

	// An upload that arrived keeps its key.
	must(t, "release", f.Store.ReleaseFileUpload(t.Context(), claim.ProjectID, claim.Key, claim.InputHash, claim.PolarisID, owner.LeaseToken))
	f.claimUpload(t, retry, store.FileUploadClaimReplay)

	for name, invalid := range map[string]func(*store.FileUploadClaim){
		"no key":         func(claim *store.FileUploadClaim) { claim.Key = " " },
		"no file":        func(claim *store.FileUploadClaim) { claim.PolarisID = "" },
		"no input":       func(claim *store.FileUploadClaim) { claim.InputHash = "" },
		"expired lease":  func(claim *store.FileUploadClaim) { claim.LeaseExpiresAt = start },
		"short lifetime": func(claim *store.FileUploadClaim) { claim.ExpiresAt = claim.LeaseExpiresAt },
	} {
		claim := f.uploadClaim("invalid", "content", "d", start)
		invalid(&claim)
		if _, err := f.Store.ClaimFileUpload(t.Context(), claim, start); err == nil {
			t.Errorf("a claim with %s was accepted", name)
		}
	}
}

func testUploadClaimOfDeletedFile(t *testing.T, f Fixture) {
	claim := f.uploadClaim("key", "content", "a", start)
	owner := f.claimUpload(t, claim, store.FileUploadClaimAcquired)
	file := f.blobFile("a", 10)
	f.upload(t, file)
	must(t, "complete", f.completeUpload(t, claim, owner.LeaseToken))
	f.tombstone(t, file)

	again := f.uploadClaim("key", "content", "b", after(time.Hour))
	equal(t, "file while the old one is deleted", f.claimUpload(t, again, store.FileUploadClaimAcquired).PolarisID, again.PolarisID)
	again.LeaseExpiresAt = after(2 * time.Hour)
	f.claimUpload(t, again, store.FileUploadClaimAcquired)

	other := f.uploadClaim("other", "content", "c", start)
	owner = f.claimUpload(t, other, store.FileUploadClaimAcquired)
	f.create(t, f.inlineFile("c", "content"))
	must(t, "complete", f.completeUpload(t, other, owner.LeaseToken))
	f.tombstone(t, f.inlineFile("c", "content"))
	next := f.uploadClaim("other", "content", "d", start)
	equal(t, "file when the old one is gone", f.claimUpload(t, next, store.FileUploadClaimAcquired).PolarisID, next.PolarisID)
}

// The key of a failed upload is free at once, although its object still has to be deleted.
func testUploadClaimOfAbortedUpload(t *testing.T, f Fixture) {
	claim := f.uploadClaim("key", "content", "a", start)
	owner := f.claimUpload(t, claim, store.FileUploadClaimAcquired)
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), f.blobFile("a", 10), after(time.Hour)))
	must(t, "abort upload", f.Store.AbortFileBlobUpload(t.Context(), claim.PolarisID, start))
	must(t, "release", f.Store.ReleaseFileUpload(t.Context(), claim.ProjectID, claim.Key, claim.InputHash, claim.PolarisID, owner.LeaseToken))
	equal(t, "claims after release", f.count(t, "file_upload_claims"), 0)
	equal(t, "files in deletion", f.count(t, "files"), 1)
}

func testUploadClaimTakeover(t *testing.T, f Fixture) {
	claim := f.uploadClaim("key", "content", "a", start)
	first := f.claimUpload(t, claim, store.FileUploadClaimAcquired)
	renew := func(token int64, until time.Time) error {
		return f.Store.RenewFileUpload(t.Context(), claim.ProjectID, claim.Key, claim.InputHash, claim.PolarisID, token, until)
	}
	must(t, "renew", renew(first.LeaseToken, after(2*time.Minute)))
	f.claimUpload(t, f.uploadClaim("key", "content", "b", after(90*time.Second)), store.FileUploadClaimInProgress)
	wantError(t, "renew beyond the lifetime", renew(first.LeaseToken, claim.ExpiresAt), store.ErrNotFound)

	// The next attempt continues the upload under the same ID.
	must(t, "begin upload", f.Store.BeginFileBlobUpload(t.Context(), f.blobFile("a", 10), after(time.Hour)))
	second := f.claimUpload(t, f.uploadClaim("key", "content", "b", after(2*time.Minute)), store.FileUploadClaimAcquired)
	equal(t, "continued file", second.PolarisID, claim.PolarisID)
	wantError(t, "complete before the file has arrived", f.completeUpload(t, claim, second.LeaseToken), store.ErrNotFound)

	must(t, "release after takeover",
		f.Store.ReleaseFileUpload(t.Context(), claim.ProjectID, claim.Key, claim.InputHash, claim.PolarisID, first.LeaseToken))
	must(t, "commit upload", f.Store.CommitFileBlobUpload(t.Context(), claim.PolarisID, start))
	wantError(t, "renew after takeover", renew(first.LeaseToken, after(time.Hour)), store.ErrNotFound)
	wantError(t, "complete after takeover", f.completeUpload(t, claim, first.LeaseToken), store.ErrNotFound)
	must(t, "renew as the owner", renew(second.LeaseToken, after(time.Hour)))
	must(t, "complete as the owner", f.completeUpload(t, claim, second.LeaseToken))
}

func testUploadClaimExpiry(t *testing.T, f Fixture) {
	released := f.uploadClaim("released", "content", "released", start)
	owner := f.claimUpload(t, released, store.FileUploadClaimAcquired)
	must(t, "release", f.Store.ReleaseFileUpload(t.Context(), f.ProjectID, released.Key, released.InputHash, released.PolarisID, owner.LeaseToken))
	equal(t, "claims after release", f.count(t, "file_upload_claims"), 0)

	for index, key := range []string{"a", "b", "c"} {
		f.claimUpload(t, f.uploadClaim(key, "content", key, after(time.Duration(index)*time.Minute)), store.FileUploadClaimAcquired)
	}
	// An expired key is free for another file.
	f.claimUpload(t, f.uploadClaim("a", "other", "d", after(24*time.Hour)), store.FileUploadClaimAcquired)
	for _, want := range []int64{1, 1, 0} {
		purged, err := f.Store.PurgeFileUploadClaims(t.Context(), after(25*time.Hour), 1)
		must(t, "purge upload claims", err)
		equal(t, "purged claims", purged, want)
	}
	equal(t, "remaining claims", f.count(t, "file_upload_claims"), 1)
}

func testParallelUploadClaims(t *testing.T, f Fixture) {
	const workers = 8
	outcomes := make([]store.FileUploadClaimResult, workers)
	for _, err := range together(workers, func(worker int) (err error) {
		claim := f.uploadClaim("key", "content", strconv.Itoa(worker), start)
		outcomes[worker], err = f.Store.ClaimFileUpload(t.Context(), claim, start)
		return err
	}) {
		must(t, "claim upload", err)
	}
	owners := map[string]int{}
	for _, result := range outcomes {
		owners[result.PolarisID]++
		if result.Outcome == store.FileUploadClaimAcquired {
			owners["acquired"]++
		}
	}
	if owners["acquired"] != 1 || len(owners) != 2 {
		t.Fatalf("outcomes = %+v, want one owner and one file", outcomes)
	}
}
