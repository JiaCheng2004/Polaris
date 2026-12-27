package config

import (
	"cmp"
	"fmt"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const (
	// DefaultRealtimeSessionTTL is the session lifetime of a realtime model that
	// does not set session_ttl.
	DefaultRealtimeSessionTTL = 10 * time.Minute
	// MaxProviderRuntimeAuthorityRetention is the furthest a retained authority
	// may be kept in the future.
	MaxProviderRuntimeAuthorityRetention = 8 * 24 * time.Hour
)

// ProviderConnection is what it takes to reach one provider account: the name
// the operator gave this revision, its credentials, and its transport.
type ProviderConnection struct {
	DeploymentID      string        `yaml:"deployment_id"`
	APIKey            string        `yaml:"credentials.api_key"`
	AccessKeyID       string        `yaml:"credentials.access_key_id"`
	AccessKeySecret   string        `yaml:"credentials.access_key_secret"`
	SessionToken      string        `yaml:"credentials.session_token"`
	AppID             string        `yaml:"credentials.app_id"`
	SpeechAPIKey      string        `yaml:"credentials.speech_api_key"`
	SpeechAccessToken string        `yaml:"credentials.speech_access_token"`
	CredentialsFile   string        `yaml:"credentials.credentials_file"`
	ProjectName       string        `yaml:"credentials.project_name"`
	ProjectID         string        `yaml:"credentials.project_id"`
	Location          string        `yaml:"credentials.location"`
	BaseURL           string        `yaml:"transport.base_url"`
	FilesBaseURL      string        `yaml:"transport.files_base_url"`
	Timeout           time.Duration `yaml:"transport.timeout"`
	Retry             RetryConfig   `yaml:"transport.retry"`
}

// hasCredentials reports whether anything is set that identifies an account.
func (c ProviderConnection) hasCredentials() bool {
	return cmp.Or(c.APIKey, c.AccessKeyID, c.AccessKeySecret, c.SessionToken, c.AppID, c.SpeechAPIKey,
		c.SpeechAccessToken, c.CredentialsFile, c.ProjectName, c.ProjectID, c.Location) != ""
}

// RetryConfig configures retries of one provider call.
type RetryConfig struct {
	MaxAttempts  int           `yaml:"max_attempts"`
	InitialDelay time.Duration `yaml:"initial_delay"`
}

// ProviderCleanupAuthorityConfig retains the exact connection revision that
// owns provider-native artifacts created before a credential rotation. It has
// no model catalog because retired authorities may delete only; they can never
// become request-routing candidates.
type ProviderCleanupAuthorityConfig = ProviderConnection

// ProviderConfig is one enabled provider: its active connection, its billing
// selectors, the connections it retains, and its models.
type ProviderConfig struct {
	ProviderConnection
	PricingTier        string
	PricingDeployment  string
	CleanupAuthorities []ProviderCleanupAuthorityConfig
	RuntimeAuthorities []ProviderRuntimeAuthorityConfig
	Models             map[string]ModelConfig
}

// ProviderRuntimeAuthorityConfig retains a previous connection revision only
// for capabilities and jobs that were already issued against that revision.
// Its models live in a continuation-only registry and are never candidates for
// aliases, selectors, fallback, new job dispatch, or provider-file reuse.
type ProviderRuntimeAuthorityConfig struct {
	ProviderConnection
	RetainUntil string
	Models      map[string]ModelConfig
}

// RuntimeEnabled reports whether the configured authority is complete enough
// for the provider family to register request-serving adapters. Provider model
// templates without credentials remain documentation/configuration data and
// are not part of the production billing or routing surface.
func (p ProviderConfig) RuntimeEnabled(providerName string) bool {
	return p.missingCredentials(providerName) == ""
}

// missingCredentials names the credentials that the provider family needs when
// the connection does not have them. It returns "" for a complete connection.
func (c ProviderConnection) missingCredentials(family string) string {
	set := func(values ...string) bool {
		for _, value := range values {
			if value == "" {
				return false
			}
		}
		return true
	}
	switch family {
	case "bedrock":
		if !set(c.AccessKeyID, c.AccessKeySecret, c.Location) {
			return "access_key_id, access_key_secret, and location"
		}
	case "bytedance":
		if !set(c.APIKey) && !set(c.AccessKeyID, c.AccessKeySecret) && !set(c.SpeechAPIKey) && !set(c.AppID, c.SpeechAccessToken) {
			return "a complete API, access-key, speech-key, or app-token credential set"
		}
	case "google-vertex":
		if !set(c.ProjectID, c.Location) {
			return "project_id and location"
		}
	case "ollama":
	default:
		if !set(c.APIKey) {
			return "api_key"
		}
	}
	return ""
}

// ParseProviderRuntimeAuthorityRetainUntil reads a retain_until value, which
// must be an RFC 3339 timestamp in UTC with a Z suffix.
func ParseProviderRuntimeAuthorityRetainUntil(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, err
	}
	if canonical := parsed.UTC().Format(time.RFC3339); value != canonical {
		return time.Time{}, fmt.Errorf("value must use UTC Z form %q", canonical)
	}
	return parsed.UTC(), nil
}

// Expired reports whether the retention period is over at the given time. An
// authority with an unreadable retain_until has not expired; it is invalid.
func (a ProviderRuntimeAuthorityConfig) Expired(now time.Time) bool {
	retainUntil, err := ParseProviderRuntimeAuthorityRetainUntil(a.RetainUntil)
	return err == nil && !retainUntil.After(now)
}

// ModelConfig describes one model. Values that the configuration does not
// override come from the provider catalog.
type ModelConfig struct {
	Modality         modality.Modality     `yaml:"modality"`
	Capabilities     []modality.Capability `yaml:"capabilities"`
	ContextWindow    int                   `yaml:"context_window"`
	MaxOutputTokens  int                   `yaml:"max_output_tokens"`
	OutputFormats    []string              `yaml:"output_formats"`
	MinDurationMs    int                   `yaml:"min_duration_ms"`
	MaxDurationMs    int                   `yaml:"max_duration_ms"`
	SampleRatesHz    []int                 `yaml:"sample_rates_hz"`
	Dimensions       int                   `yaml:"dimensions"`
	Endpoint         string                `yaml:"endpoint"`
	MaxDuration      int                   `yaml:"max_duration"`
	AllowedDurations []int                 `yaml:"allowed_durations"`
	AspectRatios     []string              `yaml:"aspect_ratios"`
	Resolutions      []string              `yaml:"resolutions"`
	Cancelable       bool                  `yaml:"cancelable"`
	Voices           []string              `yaml:"voices"`
	Formats          []string              `yaml:"formats"`
	AudioPipeline    AudioPipelineConfig   `yaml:"audio_pipeline"`
	RealtimeSession  AudioRealtimeConfig   `yaml:"realtime_session"`
	SessionTTL       time.Duration         `yaml:"session_ttl"`
}

// AudioPipelineConfig builds an audio model from a transcription, a chat, and a
// speech model of the same provider.
type AudioPipelineConfig struct {
	ChatModel string `yaml:"chat_model"`
	STTModel  string `yaml:"stt_model"`
	TTSModel  string `yaml:"tts_model"`
}

// AudioRealtimeConfig connects an audio model to a provider realtime API.
type AudioRealtimeConfig struct {
	Transport  string `yaml:"transport"`
	Auth       string `yaml:"auth"`
	URL        string `yaml:"url"`
	Model      string `yaml:"model"`
	ResourceID string `yaml:"resource_id"`
	AppKey     string `yaml:"app_key"`
}

// ProviderManifestConfig controls the runtime certification gate. The gate is
// optional in evaluation profiles and mandatory in production.
type ProviderManifestConfig struct {
	Enabled                bool                               `yaml:"enabled"`
	Directory              string                             `yaml:"directory"`
	MaxEvidenceAge         time.Duration                      `yaml:"max_evidence_age"`
	AllowQuarantined       bool                               `yaml:"allow_quarantined"`
	AllowPreview           bool                               `yaml:"allow_preview"`
	AllowExperimental      bool                               `yaml:"allow_experimental"`
	AllowDeprecated        bool                               `yaml:"allow_deprecated"`
	AllowFaithfulEmulation bool                               `yaml:"allow_faithful_emulation"`
	Contexts               map[string]ProviderManifestContext `yaml:"contexts"`
	ModelDigests           map[string]string                  `yaml:"model_digests"`
}

// ProviderManifestContext selects the certified deployment and region of a
// provider.
type ProviderManifestContext struct {
	Deployment string `yaml:"deployment"`
	Region     string `yaml:"region"`
}
