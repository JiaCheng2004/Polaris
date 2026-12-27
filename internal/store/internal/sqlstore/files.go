package sqlstore

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

// FileUsage is the space that the stored files of a project take up.
type FileUsage struct {
	Bytes       int64
	Count       int64
	StagedBytes int64
}

// ScanFileUsage reads the totals of a project.
func ScanFileUsage(row Row) (usage FileUsage, err error) {
	err = row.Scan(&usage.Bytes, &usage.Count, &usage.StagedBytes)
	return usage, err
}

// Admit reports whether the project may store one more file.
func (usage FileUsage) Admit(file store.File) error {
	if file.Size <= 0 {
		return errors.New("file admission requires a positive size")
	}
	nextBytes, nextCount := usage.Bytes+file.Size, usage.Count+1
	overflow := nextBytes < usage.Bytes
	tooLarge := file.AdmissionLimitBytes > 0 && nextBytes > file.AdmissionLimitBytes
	tooMany := file.AdmissionLimitCount > 0 && nextCount > file.AdmissionLimitCount
	if overflow || tooLarge || tooMany {
		return &store.FileAdmissionError{
			Kind:         store.ErrFileQuotaExceeded,
			CurrentBytes: usage.Bytes, CurrentCount: usage.Count,
			NextBytes: nextBytes, NextCount: nextCount,
			LimitBytes: file.AdmissionLimitBytes, LimitCount: file.AdmissionLimitCount,
		}
	}
	if file.LifecycleState != store.FileLifecycleStaging {
		return nil
	}
	limit := file.AdmissionLimitStagedBytes
	if limit <= 0 {
		limit = store.MaxProjectStagedFileBytes
	}
	if usage.StagedBytes > limit-file.Size {
		return &store.FileAdmissionError{
			Kind:         store.ErrFileStagingLimitExceeded,
			CurrentBytes: usage.StagedBytes, NextBytes: usage.StagedBytes + file.Size, LimitBytes: limit,
		}
	}
	return nil
}

// UploadClaim is a stored claim on an Idempotency-Key, with the state of the
// file that it names. The state is empty without such a file.
type UploadClaim struct {
	InputHash      string
	PolarisID      string
	LeaseToken     int64
	LeaseExpiresAt time.Time
	ExpiresAt      time.Time
	Completed      bool
	FileState      store.FileLifecycleState
}

// ScanUploadClaim reads an upload claim.
func ScanUploadClaim(row Row) (claim UploadClaim, err error) {
	err = row.Scan(&claim.InputHash, &claim.PolarisID, &claim.LeaseToken, &claim.LeaseExpiresAt, &claim.ExpiresAt,
		&claim.Completed, &claim.FileState)
	return claim, err
}

// Answer tells a request with the same key what it may do.
func (claim UploadClaim) Answer(request store.FileUploadClaim, now time.Time) store.FileUploadClaimResult {
	acquired := store.FileUploadClaimResult{
		Outcome: store.FileUploadClaimAcquired, PolarisID: request.PolarisID, LeaseToken: claim.LeaseToken + 1,
	}
	switch {
	case !claim.ExpiresAt.After(now):
		return acquired
	case claim.InputHash != request.InputHash:
		return store.FileUploadClaimResult{Outcome: store.FileUploadClaimConflict, PolarisID: claim.PolarisID}
	case claim.FileState == store.FileLifecycleActive:
		return store.FileUploadClaimResult{Outcome: store.FileUploadClaimReplay, PolarisID: claim.PolarisID}
	case claim.LeaseExpiresAt.After(now):
		return store.FileUploadClaimResult{Outcome: store.FileUploadClaimInProgress, PolarisID: claim.PolarisID}
	}
	// The next attempt continues an unfinished upload under its ID. The ID of a
	// deleted file is never used again.
	unfinished := claim.FileState == store.FileLifecycleStaging || claim.FileState == "" && !claim.Completed
	if unfinished {
		acquired.PolarisID = claim.PolarisID
	}
	return acquired
}

// CheckUploadClaim refuses incomplete claims.
func CheckUploadClaim(claim store.FileUploadClaim, now time.Time) error {
	if anyBlank(claim.ProjectID, claim.Key, claim.InputHash, claim.PolarisID) || len(claim.Key) > 255 ||
		!claim.LeaseExpiresAt.After(now) || !claim.ExpiresAt.After(claim.LeaseExpiresAt) {
		return errors.New("file upload claim requires project, bounded key, input hash, file id, lease, and retention")
	}
	return nil
}

// CheckBlobUpload refuses uploads that could not be cleaned up.
func CheckBlobUpload(file store.File, cleanupAfter time.Time) error {
	if anyBlank(file.BlobKey, file.BlobNamespace) || cleanupAfter.IsZero() {
		return errors.New("blob upload requires a blob key, a namespace, and a cleanup deadline")
	}
	return nil
}

// SameUpload reports whether the stored file belongs to an earlier attempt of
// the same upload.
func SameUpload(stored, file store.File) bool {
	return stored.LifecycleState == store.FileLifecycleStaging && stored.ProjectID == file.ProjectID &&
		stored.Sha256 == file.Sha256 && stored.BlobKey == file.BlobKey && stored.BlobNamespace == file.BlobNamespace
}

// CheckMaterializationClaim refuses incomplete claims.
func CheckMaterializationClaim(claim store.FileProviderMaterializationClaim, now time.Time) error {
	if anyBlank(claim.ClaimID, claim.PolarisID, claim.Provider, claim.Namespace, claim.CleanupScope, claim.ModelID, claim.Operation) ||
		!claim.Purpose.Valid() {
		return errors.New("provider materialization claim requires file, authority, model, operation, and purpose")
	}
	if claim.CreatedAt.IsZero() || !claim.LeaseExpiresAt.After(now) || !claim.LeaseExpiresAt.After(claim.CreatedAt) {
		return errors.New("provider materialization claim requires a future lease and creation time")
	}
	return nil
}

// CheckProviderHandle refuses handles that could not be cleaned up.
func CheckProviderHandle(handle store.FileProviderHandle) error {
	if anyBlank(handle.PolarisID, handle.Namespace, handle.CleanupScope, handle.Provider, handle.ModelID, handle.Operation, handle.ProviderFileID) ||
		!handle.Purpose.Valid() {
		return errors.New("provider handle requires file, namespace, cleanup scope, provider, model, operation, provider file id, and purpose")
	}
	return nil
}

func anyBlank(values ...string) bool {
	return slices.ContainsFunc(values, func(value string) bool { return strings.TrimSpace(value) == "" })
}

// HandleElection is the outcome for an uploaded provider file.
type HandleElection struct {
	Result store.FileProviderMaterializationResult
	// Publish means that the uploaded file becomes the handle of its namespace.
	Publish bool
	// Discard means that the uploaded file must be deleted at the provider.
	Discard bool
}

// HandleCandidate is an uploaded provider file and what the database knows
// about it.
type HandleCandidate struct {
	Handle store.FileProviderHandle
	// Current is the stored handle of the same file and namespace, if any.
	Current *store.FileProviderHandle
	// FileActive is false when the file was deleted during the upload.
	FileActive bool
	// HoldsClaim is false when another upload took the claim over.
	HoldsClaim bool
	// Discarded means that the deletion of this provider file was scheduled
	// before.
	Discarded bool
}

// Elect decides whether requests use the uploaded file. A repeated call for the
// same file gives the same answer, so a commit with an unknown outcome can be
// repeated.
func (candidate HandleCandidate) Elect(now time.Time) HandleElection {
	var election HandleElection
	live := candidate.Current != nil && candidate.Current.Live(now)
	switch {
	case candidate.Discarded:
		// A provider may answer the same content with the same ID. A file that is
		// or was being deleted must not come back into use.
	case live && candidate.Current.ProviderFileID == candidate.Handle.ProviderFileID:
		election.Result.CandidateWon = true
	case candidate.FileActive && candidate.HoldsClaim:
		election.Publish = true
		election.Result = store.FileProviderMaterializationResult{Winner: &candidate.Handle, CandidateWon: true}
		return election
	default:
		election.Discard = true
	}
	if live && candidate.FileActive {
		election.Result.Winner = candidate.Current
	}
	return election
}

// SameAuthority reports whether the uploaded file belongs to the claim. A
// mismatch would leave a file that no configured account can delete.
func SameAuthority(claim store.FileProviderMaterializationClaim, handle store.FileProviderHandle) bool {
	return claim.PolarisID == handle.PolarisID && claim.Namespace == handle.Namespace &&
		claim.Provider == handle.Provider && claim.CleanupScope == handle.CleanupScope &&
		claim.ModelID == handle.ModelID && claim.Operation == handle.Operation && claim.Purpose == handle.Purpose
}
