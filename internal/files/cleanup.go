package files

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/durable/backlog"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

const (
	cleanupBatch = 100
	// cleanupLease is far longer than one deletion may take, so that no other
	// worker repeats it.
	cleanupLease     = 2 * time.Minute
	cleanupTaskLimit = 30 * time.Second
	cleanupSaveLimit = 10 * time.Second

	// handoverTime is how long a copy in the account of a former connection stays in
	// use. While a connection is replaced, servers with the old and the new
	// configuration run at the same time, and each has the copies in its own account.
	handoverTime = 24 * time.Hour
)

// CleanupStore is what the Cleaner needs from the file store.
type CleanupStore interface {
	TombstoneExpiredFiles(ctx context.Context, now time.Time, limit int) (int64, error)
	TombstoneAbandonedFileUploads(ctx context.Context, now time.Time, limit int) (int64, error)
	PurgeFileUploadClaims(ctx context.Context, now time.Time, limit int) (int64, error)
	ReapFileProviderMaterializations(ctx context.Context, now time.Time, limit int) ([]store.FileProviderMaterializationClaim, error)
	RetireFileProviderHandles(ctx context.Context, provider, cleanupScope string, now time.Time, age, grace time.Duration, limit int) (int64, error)
	ClaimFileCleanupTask(ctx context.Context, now time.Time, lease time.Duration) (*store.FileCleanupTask, error)
	CompleteFileCleanupTask(ctx context.Context, taskID string, leaseToken int64, completedAt time.Time) (bool, error)
	RetryFileCleanupTask(ctx context.Context, taskID string, leaseToken int64, availableAt time.Time, reason string) error
}

type CleanupAuthorityStore interface {
	ListFileCleanupScopes(ctx context.Context, now time.Time) ([]store.FileCleanupScope, error)
}

// CleanupRegistry knows the configured provider accounts by their scope.
type CleanupRegistry interface {
	FileCleanupScopes(provider string) ([]string, error)
	// FormerFileScopes returns the accounts that store no new files, by provider.
	FormerFileScopes() map[string][]string
	// GetFileCleanupAdapter fails unless exactly this account is configured.
	GetFileCleanupAdapter(provider, scope string) (modality.FilesAdapter, error)
}

// ValidateCleanupAuthorities checks that the server can still delete everything
// it has stored outside the database.
func ValidateCleanupAuthorities(ctx context.Context, appStore CleanupAuthorityStore, cfg *config.Config, registry CleanupRegistry) error {
	if err := validateBlobAuthorities(cfg.Files); err != nil {
		return err
	}
	scopes, err := appStore.ListFileCleanupScopes(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	blobScopes, blobErr := BlobStoreNamespaces(cfg)
	for _, persisted := range scopes {
		switch persisted.Kind {
		case store.FileCleanupBlob:
			if blobErr != nil || !slices.Contains(blobScopes, persisted.Scope) {
				return errors.New("files are stored through a connection that is not configured; it has to stay in files.storage.retained_authorities, and its key in files.lifecycle.keys, until they are deleted")
			}
		case store.FileCleanupProvider:
			current, err := registry.FileCleanupScopes(persisted.Provider)
			if err != nil || !slices.Contains(current, persisted.Scope) {
				return fmt.Errorf("provider %q has files from a connection that is not configured; it has to stay in cleanup_authorities of the provider, and its key in files.lifecycle.keys, until they are deleted", persisted.Provider)
			}
		default:
			return fmt.Errorf("unknown persisted file cleanup scope kind %q", persisted.Kind)
		}
	}
	return nil
}

// Cleaner deletes files in the object store and at the providers. Calls to
// providers pass the execution.Gate of the caller's context.
type Cleaner struct {
	Store CleanupStore
}

// CleanupResult counts what one run has done.
type CleanupResult struct {
	ExpiredTombstoned     int64
	UploadsTombstoned     int64
	UploadClaimsPurged    int64
	ProviderUploadsReaped int64
	ProviderFilesRetired  int64
	Completed             int
	Retried               int
	FilesFinalized        int
}

// Sweep ends what has expired or crashed and then works through the cleanup
// tasks that are due. A step that fails does not stop the steps behind it.
func (cleaner Cleaner) Sweep(ctx context.Context, cfg *config.Config, registry CleanupRegistry) (CleanupResult, error) {
	if cleaner.Store == nil || cfg == nil || registry == nil {
		return CleanupResult{}, errors.New("file cleanup requires a store, a config, and a registry")
	}
	now := time.Now().UTC()
	result := CleanupResult{}
	type step struct {
		name  string
		count *int64
		run   func(ctx context.Context, now time.Time, limit int) (int64, error)
	}
	steps := []step{
		{"tombstone abandoned file uploads", &result.UploadsTombstoned, cleaner.Store.TombstoneAbandonedFileUploads},
		{"tombstone expired files", &result.ExpiredTombstoned, cleaner.Store.TombstoneExpiredFiles},
		{"purge file upload claims", &result.UploadClaimsPurged, cleaner.Store.PurgeFileUploadClaims},
		{"end crashed provider uploads", &result.ProviderUploadsReaped, cleaner.reapProviderUploads},
	}
	for provider, scopes := range registry.FormerFileScopes() {
		for _, scope := range scopes {
			steps = append(steps, step{"retire files of a former account of " + provider, &result.ProviderFilesRetired,
				func(ctx context.Context, now time.Time, limit int) (int64, error) {
					// The grace period outlasts every request that may still use a file.
					return cleaner.Store.RetireFileProviderHandles(ctx, provider, scope, now, handoverTime, cfg.Files.Lifecycle.UploadGracePeriod, limit)
				}})
		}
	}
	var failures []error
	for _, step := range steps {
		count, err := backlog.Drain(ctx, cleanupBatch, func(ctx context.Context, limit int) (int64, error) {
			return step.run(ctx, now, limit)
		})
		*step.count += count
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", step.name, err))
		}
	}
	_, err := backlog.Drain(ctx, 1, func(ctx context.Context, _ int) (int64, error) {
		task, err := cleaner.Store.ClaimFileCleanupTask(ctx, time.Now().UTC(), cleanupLease)
		if err != nil || task == nil {
			return 0, err
		}
		return 1, cleaner.handle(ctx, cfg, registry, task, &result)
	})
	return result, errors.Join(append(failures, err)...)
}

func (cleaner Cleaner) reapProviderUploads(ctx context.Context, now time.Time, limit int) (int64, error) {
	reaped, err := cleaner.Store.ReapFileProviderMaterializations(ctx, now, limit)
	for _, claim := range reaped {
		slog.WarnContext(ctx, "an upload to a provider did not finish and may have left a file there",
			"file_id", claim.PolarisID, "provider", claim.Provider, "model", claim.ModelID, "started_at", claim.CreatedAt)
	}
	return int64(len(reaped)), err
}

func (cleaner Cleaner) handle(ctx context.Context, cfg *config.Config, registry CleanupRegistry, task *store.FileCleanupTask, result *CleanupResult) error {
	failure := cleaner.deleteExternal(ctx, cfg, registry, task)

	// The outcome is saved even when ctx has ended. Otherwise the deletion would
	// be repeated.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupSaveLimit)
	defer cancel()
	now := time.Now().UTC()
	if failure != nil {
		reason := failureReason(failure)
		slog.WarnContext(ctx, "file cleanup failed", "task_id", task.ID, "file_id", task.PolarisID, "kind", task.Kind,
			"provider", task.Provider, "attempt", task.AttemptCount, "error", reason)
		retryAt := now.Add(cleanupRetryDelay(task.ID, task.AttemptCount))
		if err := cleaner.Store.RetryFileCleanupTask(ctx, task.ID, task.LeaseToken, retryAt, reason); err != nil {
			return fmt.Errorf("retry file cleanup task: %w", err)
		}
		result.Retried++
		return nil
	}
	purged, err := cleaner.Store.CompleteFileCleanupTask(ctx, task.ID, task.LeaseToken, now)
	if err != nil {
		return fmt.Errorf("complete file cleanup task: %w", err)
	}
	result.Completed++
	if purged {
		result.FilesFinalized++
	}
	return nil
}

func (cleaner Cleaner) deleteExternal(ctx context.Context, cfg *config.Config, registry CleanupRegistry, task *store.FileCleanupTask) error {
	budget := cfg.Reliability.AttemptBudget
	ctx, cancel := execution.WithScope(ctx, budget.MaxAttempts, cleanupTaskLimit, budget.StreamIdleTimeout)
	defer cancel()
	switch task.Kind {
	case store.FileCleanupBlob:
		blobStore, err := BlobStoreForNamespace(cfg.Files, task.BlobNamespace)
		if err != nil {
			return err
		}
		return blobStore.Delete(ctx, task.BlobKey)
	case store.FileCleanupProvider:
		if expires := task.ProviderExpiresAt; expires != nil && !expires.After(time.Now()) {
			// The provider has deleted the file. Some providers refuse the deletion of
			// such a file, and its account may no longer be configured.
			return nil
		}
		adapter, err := registry.GetFileCleanupAdapter(task.Provider, task.ProviderCleanupScope)
		if err != nil {
			return fmt.Errorf("the provider account that owns the file is not configured: %w", err)
		}
		return adapter.Delete(ctx, task.ProviderFileID)
	default:
		return fmt.Errorf("unsupported file cleanup kind %q", task.Kind)
	}
}

// failureReason describes an error for operators. It leaves out addresses, which
// can contain a credential.
func failureReason(err error) string {
	if refusal, ok := errors.AsType[*apierror.APIError](err); ok {
		reason := fmt.Sprintf("%s (status %d)", refusal.Code, refusal.Status)
		if refusal.Upstream != "" {
			reason += ": " + refusal.Upstream
		}
		return reason
	}
	if request, ok := errors.AsType[*url.Error](err); ok {
		err = request.Err
	}
	return err.Error()
}

func cleanupRetryDelay(taskID string, attempt int) time.Duration {
	exponent := min(max(attempt, 1)-1, 12)
	delay := min(time.Second<<exponent, time.Hour)
	digest := sha256.Sum256([]byte(taskID))
	jitterBasisPoints := int64(binary.BigEndian.Uint16(digest[:2])) % 2501
	return delay + time.Duration(int64(delay)*jitterBasisPoints/10000)
}
