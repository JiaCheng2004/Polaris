package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// ErrNotFound means that the record does not exist, or not in this project.
var ErrNotFound = errors.New("record not found")

// ErrConflict means that there is a record with this ID or name already.
var ErrConflict = errors.New("record exists already")

// NewID returns a random ID for a record.
func NewID() string {
	var data [16]byte
	_, _ = rand.Read(data[:])
	return hex.EncodeToString(data[:])
}

type Project struct {
	ID          string
	Name        string
	Description string
	CreatedAt   time.Time
	ArchivedAt  *time.Time
}

type VirtualKey struct {
	ID                string
	ProjectID         string
	Name              string
	KeyHash           string
	KeyPrefix         string
	RateLimit         string
	AllowedModels     []string
	AllowedModalities []modality.Modality
	AllowedToolsets   []string
	AllowedMCP        []string
	IsAdmin           bool
	CreatedAt         time.Time
	LastUsedAt        *time.Time
	ExpiresAt         *time.Time
	IsRevoked         bool
}

type Policy struct {
	ID                string
	ProjectID         string
	Name              string
	Description       string
	AllowedModels     []string
	AllowedModalities []modality.Modality
	AllowedToolsets   []string
	AllowedMCP        []string
	CreatedAt         time.Time
}

type BudgetMode string

const (
	BudgetModeSoft BudgetMode = "soft"
	BudgetModeHard BudgetMode = "hard"
)

func (m BudgetMode) Valid() bool {
	switch m {
	case BudgetModeSoft, BudgetModeHard:
		return true
	default:
		return false
	}
}

type Budget struct {
	ID             string
	ProjectID      string
	Name           string
	Mode           BudgetMode
	LimitUSD       float64
	LimitRequests  int64
	LimitFileBytes int64
	LimitFileCount int64
	Window         string
	CreatedAt      time.Time
}

// IdempotencyKey stores the outcome of a job-submit request keyed by the
// client-supplied Idempotency-Key, so a retry replays the original response
// instead of dispatching the operation twice.
type IdempotencyKey struct {
	Key            string
	Owner          string // the ID of the credential that sent the request
	Endpoint       string
	RequestHash    string
	ResponseStatus int
	ResponseBody   []byte
	CreatedAt      time.Time
	ExpiresAt      time.Time
}

type File struct {
	PolarisID        string
	OrganizationID   string
	ProjectID        string
	KeyID            string
	Sha256           string
	Size             int64
	MimeType         string
	OriginalFilename string
	Purpose          modality.FilePurpose
	InlineBytes      []byte
	// HasInlineBytes is populated by metadata projections without hydrating the
	// BYTEA/BLOB payload. Content projections also set it alongside InlineBytes.
	HasInlineBytes bool
	BlobKey        string
	BlobNamespace  string
	Metadata       map[string]string
	LifecycleState FileLifecycleState
	CreatedAt      time.Time
	ExpiresAt      *time.Time
	DeletedAt      *time.Time
	// Admission limits are request-snapshot values used transactionally when a
	// new active/staging row reserves project file capacity. They are not
	// persisted as file metadata.
	AdmissionLimitBytes       int64
	AdmissionLimitCount       int64
	AdmissionLimitStagedBytes int64
}

// FileLifecycleState says where a file is between its upload and its deletion.
type FileLifecycleState string

const (
	// FileLifecycleStaging means that the object is still being uploaded. The
	// file has one open blob cleanup task, which is due when the upload counts
	// as abandoned.
	FileLifecycleStaging FileLifecycleState = "staging"
	// FileLifecycleActive means that clients can use the file.
	FileLifecycleActive FileLifecycleState = "active"
	// FileLifecycleDeleting means that the file is gone for clients. The row
	// stays until every object and provider file is deleted.
	FileLifecycleDeleting FileLifecycleState = "deleting"
)

var (
	ErrFileQuotaExceeded        = errors.New("project file quota exceeded")
	ErrFileStagingLimitExceeded = errors.New("project staged file bytes exceeded")
)

// MaxProjectStagedFileBytes bounds crash-recoverable, not-yet-active upload
// reservations per project even when no explicit hard file budget exists.
const MaxProjectStagedFileBytes int64 = 1 << 30

// FileAdmissionError carries non-secret durable quota context.
type FileAdmissionError struct {
	Kind         error
	CurrentBytes int64
	CurrentCount int64
	NextBytes    int64
	NextCount    int64
	LimitBytes   int64
	LimitCount   int64
}

type FileUploadClaimOutcome string

const (
	FileUploadClaimAcquired   FileUploadClaimOutcome = "acquired"
	FileUploadClaimReplay     FileUploadClaimOutcome = "replay"
	FileUploadClaimInProgress FileUploadClaimOutcome = "in_progress"
	FileUploadClaimConflict   FileUploadClaimOutcome = "conflict"
)

type FileUploadClaim struct {
	ProjectID      string
	Key            string
	InputHash      string
	PolarisID      string
	LeaseExpiresAt time.Time
	ExpiresAt      time.Time
}

type FileUploadClaimResult struct {
	Outcome   FileUploadClaimOutcome
	PolarisID string
	// LeaseToken fences a worker after an expired claim is taken over. It is
	// populated for acquired claims and must accompany renewal/finalization.
	LeaseToken int64
}

func (e *FileAdmissionError) Error() string {
	if e == nil || e.Kind == nil {
		return "file admission rejected"
	}
	return fmt.Sprintf("%v: next bytes=%d count=%d", e.Kind, e.NextBytes, e.NextCount)
}

func (e *FileAdmissionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Kind
}

type FileFilter struct {
	ProjectID string
	Purpose   modality.FilePurpose
	Limit     int
	AfterID   string
}

type FileProviderHandle struct {
	PolarisID      string
	Provider       string
	Namespace      string
	CleanupScope   string
	ModelID        string
	Operation      string
	ProviderFileID string
	Purpose        modality.FilePurpose
	SizeBytes      int64
	MimeType       string
	ExpiresAt      *time.Time
	CreatedAt      time.Time
	RetiredAt      *time.Time
}

// ProviderFileReserve is how long before its end a provider file is replaced. A request that
// refers to it may still have to wait for the provider, or be repeated.
const ProviderFileReserve = 5 * time.Minute

// Live reports whether requests may still use the provider file.
func (handle FileProviderHandle) Live(now time.Time) bool {
	return handle.RetiredAt == nil && (handle.ExpiresAt == nil || handle.ExpiresAt.After(now.Add(ProviderFileReserve)))
}

// FileProviderMaterializationClaim fences one provider upload attempt for a
// file and provider namespace. ClaimID is an opaque, single-attempt token; a
// stale claimant can never publish its provider handle as authoritative.
type FileProviderMaterializationClaim struct {
	ClaimID        string
	PolarisID      string
	Provider       string
	Namespace      string
	CleanupScope   string
	ModelID        string
	Operation      string
	Purpose        modality.FilePurpose
	LeaseExpiresAt time.Time
	CreatedAt      time.Time
}

// FileProviderMaterializationResult describes the durable winner election for
// a completed upload. A non-winning candidate is recorded as a provider
// cleanup task in the same transaction that returns the winner.
type FileProviderMaterializationResult struct {
	Winner       *FileProviderHandle
	CandidateWon bool
}

type FileCleanupKind string

const (
	FileCleanupBlob     FileCleanupKind = "blob"
	FileCleanupProvider FileCleanupKind = "provider"
)

type FileCleanupTask struct {
	ID                   string
	OrganizationID       string
	ProjectID            string
	PolarisID            string
	Kind                 FileCleanupKind
	BlobKey              string
	BlobNamespace        string
	Provider             string
	ProviderNamespace    string
	ProviderCleanupScope string
	ProviderFileID       string
	ModelID              string
	Operation            string
	Purpose              modality.FilePurpose
	// ProviderExpiresAt is when the provider deletes its file on its own.
	ProviderExpiresAt *time.Time
	AttemptCount      int
	AvailableAt       time.Time
	LeaseToken        int64
	LeaseExpiresAt    *time.Time
	LastError         string
	CreatedAt         time.Time
}

type FileCleanupScope struct {
	Kind     FileCleanupKind
	Provider string
	Scope    string
}

type AuditEvent struct {
	ID             string    `json:"id"`
	OrganizationID string    `json:"organization_id,omitempty"`
	ProjectID      string    `json:"project_id"`
	RequestID      string    `json:"request_id"`
	ActorKeyID     string    `json:"actor_key_id"`
	Kind           string    `json:"kind"`
	ResourceType   string    `json:"resource_type"`
	ResourceID     string    `json:"resource_id"`
	MetadataJSON   string    `json:"metadata_json"`
	CreatedAt      time.Time `json:"created_at"`
}

func (event AuditEvent) requestID() string { return event.RequestID }

type ToolDefinition struct {
	ID             string
	Name           string
	Description    string
	Implementation string
	InputSchema    string
	Enabled        bool
	CreatedAt      time.Time
}

type Toolset struct {
	ID          string
	Name        string
	Description string
	ToolIDs     []string
	CreatedAt   time.Time
}

type MCPBindingKind string

const (
	MCPBindingKindUpstreamProxy MCPBindingKind = "upstream_proxy"
	MCPBindingKindLocalToolset  MCPBindingKind = "local_toolset"
)

func (k MCPBindingKind) Valid() bool {
	switch k {
	case MCPBindingKindUpstreamProxy, MCPBindingKindLocalToolset:
		return true
	default:
		return false
	}
}

type MCPBinding struct {
	ID          string
	Name        string
	Kind        MCPBindingKind
	UpstreamURL string
	ToolsetID   string
	HeadersJSON string
	Enabled     bool
	CreatedAt   time.Time
}

type APIKey struct {
	ID            string
	Name          string
	KeyHash       string
	KeyPrefix     string
	OwnerID       string
	RateLimit     string
	AllowedModels []string
	IsAdmin       bool
	CreatedAt     time.Time
	LastUsedAt    *time.Time
	ExpiresAt     *time.Time
	IsRevoked     bool
}

// RequestLog is one row of request_logs. The JSON names are its column names.
type RequestLog struct {
	ID                 string            `json:"id"`
	RequestID          string            `json:"request_id"`
	OrganizationID     string            `json:"organization_id,omitempty"`
	KeyID              string            `json:"key_id"`
	ProjectID          string            `json:"project_id,omitempty"`
	PrincipalID        string            `json:"principal_id,omitempty"`
	Model              string            `json:"model"`
	Modality           modality.Modality `json:"modality"`
	InterfaceFamily    string            `json:"interface_family,omitempty"`
	TokenSource        string            `json:"token_source,omitempty"`
	CacheStatus        string            `json:"cache_status,omitempty"`
	FallbackModel      string            `json:"fallback_model,omitempty"`
	TraceID            string            `json:"trace_id,omitempty"`
	Toolset            string            `json:"toolset,omitempty"`
	MCPBinding         string            `json:"mcp_binding,omitempty"`
	ProviderLatencyMs  int               `json:"provider_latency_ms"`
	TotalLatencyMs     int               `json:"total_latency_ms"`
	InputTokens        int               `json:"input_tokens"`
	OutputTokens       int               `json:"output_tokens"`
	TotalTokens        int               `json:"total_tokens"`
	CachedInputTokens  int               `json:"cached_input_tokens"`
	CacheWrite5mTokens int               `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int               `json:"cache_write_1h_tokens"`
	// EstimatedCost is not stored. CostNanos is the recorded cost.
	EstimatedCost float64   `json:"-"`
	CostNanos     int64     `json:"cost_nanos"`
	CostSource    string    `json:"cost_source,omitempty"`
	StatusCode    int       `json:"status_code"`
	ErrorType     string    `json:"error_type,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

func (entry RequestLog) requestID() string { return entry.RequestID }

type UsageFilter struct {
	KeyID     string
	ProjectID string
	Model     string
	Provider  string
	Modality  modality.Modality
	From      *time.Time
	To        *time.Time
}

// UsageSummaryRow is one aggregated bucket returned by SummarizeUsage. Key is the
// value of the grouping dimension ("total" for the grand totals row). Latency
// fields are sums; callers derive averages as sum/requests.
type UsageSummaryRow struct {
	Key                  string
	Requests             int64
	InputTokens          int64
	OutputTokens         int64
	CachedInputTokens    int64
	CacheWriteTokens     int64
	TotalTokens          int64
	CostUSD              float64
	Errors               int64
	ProviderLatencySumMs int64
	TotalLatencySumMs    int64
}

// AuditFilter scopes an audit-event listing. Before and BeforeID form the
// exclusive composite keyset cursor for (created_at DESC, id DESC).
type AuditFilter struct {
	ProjectID    string
	ActorKeyID   string
	Kind         string
	ResourceType string
	From         *time.Time
	To           *time.Time
	Before       *time.Time
	BeforeID     string
	Limit        int
}

type DailyUsage struct {
	Date     string  `json:"date"`
	Requests int64   `json:"requests"`
	Tokens   int64   `json:"tokens"`
	CostUSD  float64 `json:"cost_usd"`
}

type ModelUsage struct {
	Model    string  `json:"model"`
	Requests int64   `json:"requests"`
	Tokens   int64   `json:"tokens"`
	CostUSD  float64 `json:"cost_usd"`
}

type UsageReport struct {
	TotalRequests       int64            `json:"total_requests"`
	TotalTokens         int64            `json:"total_tokens"`
	TotalCost           float64          `json:"total_cost_usd"`
	CostSourceBreakdown map[string]int64 `json:"cost_source_breakdown,omitempty"`
	ByDay               []DailyUsage     `json:"by_day,omitempty"`
	ByModel             []ModelUsage     `json:"by_model,omitempty"`
}

type LoggerConfig struct {
	BufferSize    int
	FlushInterval time.Duration
}

func NewLoggerConfig(bufferSize int, flushInterval time.Duration) LoggerConfig {
	return LoggerConfig{
		BufferSize:    bufferSize,
		FlushInterval: flushInterval,
	}
}
