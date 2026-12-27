// Package store has the records of the evaluation modes, uploaded files, usage and audit
// events. Its subpackages keep them in SQLite and PostgreSQL. It also has what lies
// between them and the gateway: queues for telemetry and a cache in the process.
package store

import (
	"context"
	"errors"
	"time"
)

var (
	ErrFileCleanupLeaseLost          = errors.New("file cleanup lease lost")
	ErrFileUploadCleanupBegan        = errors.New("file upload cleanup already began")
	ErrFileMaterializationInProgress = errors.New("file provider materialization is already in progress")
	ErrFileMaterializationClaimLost  = errors.New("file provider materialization claim lost")
)

// MaxPurgeBatch is the largest number of rows that one retention or cleanup
// call accepts. Limits outside 1..MaxPurgeBatch are errors.
const MaxPurgeBatch = 10_000

// Store is everything that the SQLite and PostgreSQL stores offer. Only the
// process entry point and tests use the whole contract; every other package
// declares the few methods that it needs.
type Store interface {
	// Evaluation control plane. Production keeps these records in
	// internal/durable.
	CreateAPIKey(ctx context.Context, key APIKey) error
	GetAPIKeyByHash(ctx context.Context, keyHash string) (*APIKey, error)
	ListAPIKeys(ctx context.Context, ownerID string, includeRevoked bool) ([]APIKey, error)
	RevokeAPIKey(ctx context.Context, id string) error
	UpdateAPIKeyLastUsed(ctx context.Context, id string, usedAt time.Time) error

	CreateProject(ctx context.Context, project Project) error
	ListProjects(ctx context.Context, includeArchived bool) ([]Project, error)
	GetProject(ctx context.Context, id string) (*Project, error)

	CreateVirtualKey(ctx context.Context, key VirtualKey) error
	GetVirtualKeyByHash(ctx context.Context, keyHash string) (*VirtualKey, error)
	ListVirtualKeys(ctx context.Context, projectID string, includeRevoked bool) ([]VirtualKey, error)
	RevokeVirtualKey(ctx context.Context, id string) (projectID string, err error)
	UpdateVirtualKeyLastUsed(ctx context.Context, id string, usedAt time.Time) error

	CreatePolicy(ctx context.Context, policy Policy) error
	ListPolicies(ctx context.Context, projectID string) ([]Policy, error)
	CreateBudget(ctx context.Context, budget Budget) error
	ListBudgets(ctx context.Context, projectID string) ([]Budget, error)

	CreateToolDefinition(ctx context.Context, tool ToolDefinition) error
	ListToolDefinitions(ctx context.Context) ([]ToolDefinition, error)
	GetToolDefinition(ctx context.Context, id string) (*ToolDefinition, error)
	CreateToolset(ctx context.Context, toolset Toolset) error
	ListToolsets(ctx context.Context) ([]Toolset, error)
	GetToolset(ctx context.Context, id string) (*Toolset, error)
	CreateMCPBinding(ctx context.Context, binding MCPBinding) error
	ListMCPBindings(ctx context.Context) ([]MCPBinding, error)
	GetMCPBinding(ctx context.Context, id string) (*MCPBinding, error)

	// CheckIdempotencyKey returns the stored response of a key that has not
	// expired. PutIdempotencyKey keeps the first response for a key.
	CheckIdempotencyKey(ctx context.Context, key, owner, endpoint string) (*IdempotencyKey, bool, error)
	PutIdempotencyKey(ctx context.Context, record IdempotencyKey) error

	FileStore

	LogRequestBatch(ctx context.Context, logs []RequestLog) error
	LogAuditEvent(ctx context.Context, event AuditEvent) error
	LogAuditEventBatch(ctx context.Context, events []AuditEvent) error
	// ListAuditEvents returns the newest events first.
	ListAuditEvents(ctx context.Context, filter AuditFilter) ([]AuditEvent, error)
	GetUsage(ctx context.Context, filter UsageFilter) (UsageReport, error)
	GetUsageByModel(ctx context.Context, filter UsageFilter) (UsageReport, error)
	// SummarizeUsage adds up the request logs for each value of dimension: ""
	// (one total), "day", "model", "modality", "token_source", "cost_source",
	// "status", "error_type" or "interface_family".
	SummarizeUsage(ctx context.Context, filter UsageFilter, dimension string) ([]UsageSummaryRow, error)
	TelemetryMaintenanceStore

	// Migrate creates or upgrades the evaluation tables.
	Migrate(ctx context.Context) error
	Ping(ctx context.Context) error
	Close() error
}

// FileStore keeps uploaded files, the copies that providers hold of them, and
// the work that deletes both. A file row disappears only when nothing outside
// the database is left to delete.
type FileStore interface {
	// CreateFile stores a file whose content is in the database.
	CreateFile(ctx context.Context, file File) error
	// BeginFileBlobUpload reserves space for a file whose content goes to the
	// object store. The upload counts as abandoned after cleanupAfter. Another
	// call for the same upload moves that deadline.
	BeginFileBlobUpload(ctx context.Context, file File, cleanupAfter time.Time) error
	CommitFileBlobUpload(ctx context.Context, polarisID string, committedAt time.Time) error
	// AbortFileBlobUpload gives the reserved space back. It also works when ctx
	// has ended, because most uploads are aborted for that reason.
	AbortFileBlobUpload(ctx context.Context, polarisID string, abortedAt time.Time) error
	GetFileForProject(ctx context.Context, polarisID, projectID string) (*File, error)
	// GetFileMetadataForProject is GetFileForProject without the content.
	GetFileMetadataForProject(ctx context.Context, polarisID, projectID string) (*File, error)
	ListFiles(ctx context.Context, filter FileFilter) ([]File, error)
	SumProjectFileBytes(ctx context.Context, projectID string) (int64, error)
	CountProjectFiles(ctx context.Context, projectID string) (int64, error)

	// ClaimFileUpload makes uploads with the same Idempotency-Key take effect
	// once. The lease token proves ownership to the other three methods.
	ClaimFileUpload(ctx context.Context, claim FileUploadClaim, now time.Time) (FileUploadClaimResult, error)
	RenewFileUpload(ctx context.Context, projectID, key, inputHash, polarisID string, leaseToken int64, leaseExpiresAt time.Time) error
	CompleteFileUpload(ctx context.Context, projectID, key, inputHash, polarisID string, leaseToken int64, completedAt time.Time) error
	ReleaseFileUpload(ctx context.Context, projectID, key, inputHash, polarisID string, leaseToken int64) error
	PurgeFileUploadClaims(ctx context.Context, now time.Time, limit int) (int64, error)

	// ListFileProviderHandles returns the handles that are not retired. Some of
	// them can be expired.
	ListFileProviderHandles(ctx context.Context, polarisID string) ([]FileProviderHandle, error)
	// RetireFileProviderHandles stops the use of the provider files that an account
	// has for longer than age, for up to limit files, and has them deleted after
	// grace. It returns the number of files that had some.
	RetireFileProviderHandles(ctx context.Context, provider, cleanupScope string, now time.Time, age, grace time.Duration, limit int) (int64, error)
	// ClaimFileProviderMaterialization lets one caller at a time upload a file
	// to a provider.
	ClaimFileProviderMaterialization(ctx context.Context, claim FileProviderMaterializationClaim, now time.Time) error
	RenewFileProviderMaterialization(ctx context.Context, claimID, polarisID, namespace string, leaseExpiresAt time.Time) error
	ReleaseFileProviderMaterialization(ctx context.Context, claimID, polarisID, namespace string) error
	// CommitFileProviderMaterialization ends a claim with the uploaded provider
	// file and returns the handle that all requests use.
	CommitFileProviderMaterialization(ctx context.Context, claimID string, handle FileProviderHandle, completedAt time.Time) (FileProviderMaterializationResult, error)
	// AbandonFileProviderMaterialization ends a claim and schedules the deletion
	// of the uploaded provider file.
	AbandonFileProviderMaterialization(ctx context.Context, claimID string, handle FileProviderHandle, abandonedAt time.Time) error
	// ReapFileProviderMaterializations ends the claims of crashed uploads. Each
	// of them may have left a file at the provider that nobody can name.
	ReapFileProviderMaterializations(ctx context.Context, now time.Time, limit int) ([]FileProviderMaterializationClaim, error)

	// TombstoneFile deletes the file for clients and schedules the deletion of
	// everything outside the database.
	TombstoneFile(ctx context.Context, polarisID string, deletedAt time.Time) error
	TombstoneExpiredFiles(ctx context.Context, now time.Time, limit int) (int64, error)
	TombstoneAbandonedFileUploads(ctx context.Context, now time.Time, limit int) (int64, error)
	// ClaimFileCleanupTask leases the oldest due task. It returns nil if there is
	// none.
	ClaimFileCleanupTask(ctx context.Context, now time.Time, lease time.Duration) (*FileCleanupTask, error)
	// CompleteFileCleanupTask reports whether this was the last trace of the
	// file.
	CompleteFileCleanupTask(ctx context.Context, taskID string, leaseToken int64, completedAt time.Time) (bool, error)
	RetryFileCleanupTask(ctx context.Context, taskID string, leaseToken int64, availableAt time.Time, reason string) error
	// ListFileCleanupScopes returns every object store and provider account in
	// which the server may still have to delete something.
	ListFileCleanupScopes(ctx context.Context, now time.Time) ([]FileCleanupScope, error)
}

// TelemetryMaintenanceStore deletes old telemetry in batches.
type TelemetryMaintenanceStore interface {
	PurgeRequestLogs(ctx context.Context, olderThan time.Time, limit int) (int64, error)
	PurgeAuditEvents(ctx context.Context, olderThan time.Time, limit int) (int64, error)
}
