package config

import (
	"slices"
	"time"
)

const (
	// DefaultMaxFileUploadBytes is the upload limit when none is configured.
	DefaultMaxFileUploadBytes int64 = 50 * 1024 * 1024
	// DefaultInlineFileBytes is the largest file kept in the database by default.
	DefaultInlineFileBytes int64 = 5 * 1024 * 1024
	// MaxFileUploadBytes is the highest upload limit that can be configured.
	MaxFileUploadBytes int64 = 1 << 30
	// MultipartEnvelopeOverheadBytes is the room a request body needs beyond the
	// file it carries.
	MultipartEnvelopeOverheadBytes int64 = 1 << 20
	// MaxFileURLJSONRequestBytes limits the JSON body of a URL ingestion request.
	MaxFileURLJSONRequestBytes int64 = 1 << 20
	// DefaultMaxProjectStagedFileBytes limits unfinished uploads per project.
	DefaultMaxProjectStagedFileBytes int64 = 1 << 30
	// MaxRetentionDays is the longest retention that can be configured.
	MaxRetentionDays = 36500

	// DefaultEvaluationFileLifecycleKeyID names the built-in lifecycle key.
	DefaultEvaluationFileLifecycleKeyID = "evaluation-local"
	// DefaultEvaluationFileLifecycleKey is public and therefore only good for
	// evaluation; production validation rejects it as the active key.
	DefaultEvaluationFileLifecycleKey = "polaris-evaluation-file-lifecycle-key-000000000"
)

// StoreConfig configures the database that holds requests, files, and usage.
type StoreConfig struct {
	Driver             string        `yaml:"driver"`
	DSN                string        `yaml:"dsn"`
	MaxConnections     int           `yaml:"max_connections"`
	LogRetentionDays   int           `yaml:"log_retention_days"`
	AuditRetentionDays int           `yaml:"audit_retention_days"`
	LogBufferSize      int           `yaml:"log_buffer_size"`
	LogFlushInterval   time.Duration `yaml:"log_flush_interval"`
}

func defaultStore() StoreConfig {
	return StoreConfig{
		Driver:             "sqlite",
		DSN:                "./polaris.db",
		MaxConnections:     1,
		LogRetentionDays:   30,
		AuditRetentionDays: 365,
		LogBufferSize:      1000,
		LogFlushInterval:   5 * time.Second,
	}
}

// CacheConfig configures the shared cache, rate limiting, and response reuse.
type CacheConfig struct {
	Driver        string          `yaml:"driver"`
	URL           string          `yaml:"url"`
	TLS           CacheTLSConfig  `yaml:"tls"`
	RateLimit     RateLimitConfig `yaml:"rate_limit"`
	ResponseCache ResponseCache   `yaml:"response_cache"`
}

// CacheTLSConfig adds a private CA, a client certificate, or a server name to a
// rediss:// connection.
type CacheTLSConfig struct {
	CAFile     string `yaml:"ca_file"`
	CertFile   string `yaml:"cert_file"`
	KeyFile    string `yaml:"key_file"`
	ServerName string `yaml:"server_name"`
}

// RateLimitConfig configures request rate limiting. ParseRateLimit describes
// the format of a limit.
type RateLimitConfig struct {
	Enabled bool   `yaml:"enabled"`
	Default string `yaml:"default"`
	// FailMode controls behavior when the primary Valkey-compatible limiter is
	// unavailable: "open" (default) degrades to best-effort process-local counting
	// then allows; "closed" returns 503 to cap runaway provider spend.
	FailMode string `yaml:"fail_mode"`
}

// ResponseCache configures reuse of earlier responses.
type ResponseCache struct {
	Enabled             bool                `yaml:"enabled"`
	TTL                 time.Duration       `yaml:"ttl"`
	MaxEntriesPerModel  int                 `yaml:"max_entries_per_model"`
	SimilarityThreshold float64             `yaml:"similarity_threshold"`
	Semantic            SemanticCacheConfig `yaml:"semantic"`
}

// SemanticCacheConfig configures similarity-based response reuse. It is
// experimental and disabled by default; exact deterministic caching is the
// only response-cache mode used when this is off.
type SemanticCacheConfig struct {
	Enabled        bool    `yaml:"enabled"`
	EmbeddingModel string  `yaml:"embedding_model"` // provider/model
	MaxTurns       int     `yaml:"max_turns"`
	MaxTemperature float64 `yaml:"max_temperature"`
}

func defaultCache() CacheConfig {
	return CacheConfig{
		Driver:    "memory",
		RateLimit: RateLimitConfig{Enabled: true, Default: "60/min", FailMode: "open"},
		ResponseCache: ResponseCache{
			TTL:                 24 * time.Hour,
			MaxEntriesPerModel:  100,
			SimilarityThreshold: 0.95,
		},
	}
}

// PricingConfig configures the rate card used for cost and budgets.
type PricingConfig struct {
	File                  string `yaml:"file"`
	ReloadIntervalSeconds int    `yaml:"reload_interval_seconds"`
	FailOnMissing         bool   `yaml:"fail_on_missing"`
}

// FilesConfig configures the files API.
type FilesConfig struct {
	Enabled     bool                      `yaml:"enabled"`
	Ingestion   FileIngestionConfig       `yaml:"ingestion"`
	Storage     FileStorageConfig         `yaml:"storage"`
	Downloads   FileDownloadsConfig       `yaml:"downloads"`
	SSRF        FileSSRFConfig            `yaml:"ssrf"`
	Materialize FileMaterializationConfig `yaml:"materialization"`
	Lifecycle   FileLifecycleConfig       `yaml:"lifecycle"`
}

// FileIngestionConfig limits what can be uploaded.
type FileIngestionConfig struct {
	MaxUploadBytes int64    `yaml:"max_upload_bytes"`
	AllowedMime    []string `yaml:"allowed_mime"`
	AllowURL       bool     `yaml:"allow_url"`
}

// FileStorageConfig selects where file contents are kept.
type FileStorageConfig struct {
	InlineMaxBytes      int64                        `yaml:"inline_max_bytes"`
	MaxProjectBytes     int64                        `yaml:"max_project_bytes"`
	MaxProjectFiles     int64                        `yaml:"max_project_files"`
	MaxStagedBytes      int64                        `yaml:"max_staged_bytes_per_project"`
	BlobStore           string                       `yaml:"blob_store"`
	DeploymentID        string                       `yaml:"deployment_id"`
	DiskPath            string                       `yaml:"disk_path"`
	S3                  FileS3Config                 `yaml:"s3"`
	RetainedAuthorities []FileStorageAuthorityConfig `yaml:"retained_authorities"`
}

// FileStorageAuthorityConfig is a read/delete-only connection revision for
// objects written by an earlier active file store. Retained authorities are
// never considered by the upload path.
type FileStorageAuthorityConfig struct {
	BlobStore    string       `yaml:"blob_store"`
	DeploymentID string       `yaml:"deployment_id"`
	DiskPath     string       `yaml:"disk_path"`
	S3           FileS3Config `yaml:"s3"`
}

// FileS3Config is one S3-compatible connection.
type FileS3Config struct {
	Endpoint        string `yaml:"endpoint"`
	Bucket          string `yaml:"bucket"`
	Region          string `yaml:"region"`
	AccessKeyID     string `yaml:"access_key_id"`
	SecretAccessKey string `yaml:"secret_access_key"`
	SessionToken    string `yaml:"session_token"`
	UseSSL          bool   `yaml:"use_ssl"`
	CAFile          string `yaml:"ca_file"`
	ServerName      string `yaml:"server_name"`
	ClientCertFile  string `yaml:"client_cert_file"`
	ClientKeyFile   string `yaml:"client_key_file"`
}

// FileDownloadsConfig configures signed download links.
type FileDownloadsConfig struct {
	TokenTTL time.Duration `yaml:"token_ttl"`
}

// FileSSRFConfig limits which hosts URL ingestion may contact.
type FileSSRFConfig struct {
	AllowedSchemes []string `yaml:"allowed_schemes"`
	DenyHosts      []string `yaml:"deny_hosts"`
}

// FileMaterializationConfig limits files that are sent inline to a provider.
type FileMaterializationConfig struct {
	InlineFallbackMax int64 `yaml:"inline_fallback_max"`
}

// FileLifecycleConfig configures expiry and the keys that name file owners.
type FileLifecycleConfig struct {
	ActiveKeyID       string            `yaml:"active_key_id"`
	Keys              map[string]string `yaml:"keys"`
	UploadGracePeriod time.Duration     `yaml:"upload_grace_period"`
	DefaultTTL        time.Duration     `yaml:"default_ttl"`
	MaxTTL            time.Duration     `yaml:"max_ttl"`
}

func defaultFiles() FilesConfig {
	return FilesConfig{
		Enabled: true,
		Ingestion: FileIngestionConfig{
			MaxUploadBytes: DefaultMaxFileUploadBytes,
			AllowedMime:    slices.Clone(defaultAllowedMime),
		},
		Storage: FileStorageConfig{
			InlineMaxBytes: DefaultInlineFileBytes,
			MaxStagedBytes: DefaultMaxProjectStagedFileBytes,
			BlobStore:      "none",
			DiskPath:       "./data/files",
		},
		Downloads: FileDownloadsConfig{TokenTTL: 10 * time.Minute},
		SSRF: FileSSRFConfig{
			AllowedSchemes: []string{"https"},
			DenyHosts:      []string{"169.254.169.254", "metadata.google.internal"},
		},
		Materialize: FileMaterializationConfig{InlineFallbackMax: DefaultInlineFileBytes},
		Lifecycle: FileLifecycleConfig{
			ActiveKeyID:       DefaultEvaluationFileLifecycleKeyID,
			Keys:              map[string]string{DefaultEvaluationFileLifecycleKeyID: DefaultEvaluationFileLifecycleKey},
			UploadGracePeriod: time.Hour,
		},
	}
}

// EffectiveMaxFileUploadBytes returns the default for an unset limit.
func EffectiveMaxFileUploadBytes(value int64) int64 {
	if value <= 0 {
		return DefaultMaxFileUploadBytes
	}
	return value
}

var defaultAllowedMime = []string{
	"application/pdf",
	"application/json",
	"application/xml",
	"application/x-yaml",
	"application/yaml",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"text/*",
	"image/*",
	"audio/*",
}

// EffectiveAllowedMime returns the default for an empty list.
func EffectiveAllowedMime(patterns []string) []string {
	if len(patterns) == 0 {
		return defaultAllowedMime
	}
	return patterns
}

// EffectiveFileDownloadTTL returns the default for an unset lifetime.
func EffectiveFileDownloadTTL(value time.Duration) time.Duration {
	if value <= 0 {
		return 10 * time.Minute
	}
	return value
}
