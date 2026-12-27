package config

import "time"

// DefaultMaxBodyBytes is the request body limit when none is configured.
const DefaultMaxBodyBytes int64 = 64 * 1024 * 1024

// DeploymentProfile selects how strict validation is.
type DeploymentProfile string

const (
	// DeploymentEvaluation accepts local, in-process, and plaintext loopback
	// dependencies.
	DeploymentEvaluation DeploymentProfile = "evaluation"
	// DeploymentProduction requires durable, authenticated, TLS-protected
	// dependencies and finite limits.
	DeploymentProduction DeploymentProfile = "production"
)

// DeploymentConfig names the environment this process belongs to.
type DeploymentConfig struct {
	Profile     DeploymentProfile `yaml:"profile"`
	Environment string            `yaml:"environment"`
}

// ServerConfig configures the public HTTP listener.
type ServerConfig struct {
	Host              string        `yaml:"host"`
	Port              int           `yaml:"port"`
	ReadTimeout       time.Duration `yaml:"read_timeout"`
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"`
	WriteTimeout      time.Duration `yaml:"write_timeout"`
	IdleTimeout       time.Duration `yaml:"idle_timeout"`
	DrainDelay        time.Duration `yaml:"drain_delay"`
	ShutdownTimeout   time.Duration `yaml:"shutdown_timeout"`
	MaxBodyBytes      int64         `yaml:"max_body_bytes"`
	MaxHeaderBytes    int           `yaml:"max_header_bytes"`
	CORS              CORSConfig    `yaml:"cors"`
}

// CORSConfig controls which browser origins may call the API.
type CORSConfig struct {
	Enabled          bool          `yaml:"enabled"`
	AllowedOrigins   []string      `yaml:"allowed_origins"`
	AllowedHeaders   []string      `yaml:"allowed_headers"`
	AllowedMethods   []string      `yaml:"allowed_methods"`
	ExposedHeaders   []string      `yaml:"exposed_headers"`
	AllowCredentials bool          `yaml:"allow_credentials"`
	MaxAge           time.Duration `yaml:"max_age"`
}

func defaultServer() ServerConfig {
	return ServerConfig{
		Host:              "127.0.0.1",
		Port:              8080,
		ReadTimeout:       30 * time.Second,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		DrainDelay:        500 * time.Millisecond,
		ShutdownTimeout:   15 * time.Second,
		MaxBodyBytes:      DefaultMaxBodyBytes,
		MaxHeaderBytes:    1 << 20,
		CORS:              DefaultCORSConfig(),
	}
}

// DefaultCORSConfig allows browser clients that run on the same machine.
func DefaultCORSConfig() CORSConfig {
	return CORSConfig{
		Enabled: true,
		AllowedOrigins: []string{
			"http://localhost",
			"http://localhost:*",
			"http://127.0.0.1",
			"http://127.0.0.1:*",
			"https://localhost",
			"https://localhost:*",
			"https://127.0.0.1",
			"https://127.0.0.1:*",
		},
		AllowedHeaders: []string{
			"Accept",
			"Authorization",
			"Content-Type",
			"Idempotency-Key",
			"Last-Event-ID",
			"Mcp-Method",
			"Mcp-Name",
			"Mcp-Protocol-Version",
			"Mcp-Session-Id",
			"X-Request-ID",
		},
		AllowedMethods: []string{
			"GET",
			"POST",
			"PATCH",
			"DELETE",
			"OPTIONS",
		},
		ExposedHeaders: []string{
			"Content-Digest",
			"Content-Disposition",
			"ETag",
			"Idempotency-Replayed",
			"Mcp-Session-Id",
			"Retry-After",
			"WWW-Authenticate",
			"X-RateLimit-Remaining",
			"X-Request-ID",
			"X-Trace-ID",
			"X-Polaris-Cache",
			"X-Polaris-Fallback",
			"X-Polaris-Resolved-Model",
			"X-Polaris-Resolved-Provider",
			"X-Polaris-Routing-Mode",
		},
		MaxAge: time.Hour,
	}
}

// ObservabilityConfig configures metrics, logs, traces, and the audit trail.
type ObservabilityConfig struct {
	Metrics MetricsConfig `yaml:"metrics"`
	Logging LoggingConfig `yaml:"logging"`
	Traces  TracesConfig  `yaml:"traces"`
	Audit   AuditConfig   `yaml:"audit"`
}

// MetricsConfig configures the private operations listener.
type MetricsConfig struct {
	Enabled       bool   `yaml:"enabled"`
	Path          string `yaml:"path"`
	ListenAddress string `yaml:"listen_address"`
}

// LoggingConfig configures the process log.
type LoggingConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// TracesConfig configures OTLP trace export.
type TracesConfig struct {
	Enabled     bool    `yaml:"enabled"`
	Endpoint    string  `yaml:"endpoint"`
	Insecure    bool    `yaml:"insecure"`
	ServiceName string  `yaml:"service_name"`
	SampleRatio float64 `yaml:"sample_ratio"`
	// GenAI opts into OpenTelemetry GenAI semantic-convention span attributes
	// (gen_ai.*) at request-span close. No prompt or completion content is
	// captured.
	GenAI bool `yaml:"genai"`
}

// AuditConfig turns the audit trail on or off.
type AuditConfig struct {
	Enabled bool `yaml:"enabled"`
}

func defaultObservability() ObservabilityConfig {
	return ObservabilityConfig{
		Metrics: MetricsConfig{Enabled: true, Path: "/metrics", ListenAddress: "127.0.0.1:9090"},
		Logging: LoggingConfig{Level: "info", Format: "json"},
		Traces:  TracesConfig{ServiceName: "polaris", SampleRatio: 1},
		Audit:   AuditConfig{Enabled: true},
	}
}

// ReliabilityConfig tunes process-lifetime circuit breaking, load shedding,
// retry budgets, execution bounds, and idempotency. Evaluation leaves load
// shedding optional; production validation requires it with finite limits.
type ReliabilityConfig struct {
	Shed             ShedConfig          `yaml:"shed"`
	Breaker          BreakerConfig       `yaml:"breaker_defaults"`
	Idempotency      IdempotencyConfig   `yaml:"idempotency"`
	AttemptBudget    AttemptBudgetConfig `yaml:"attempt_budget"`
	RetryBudgetRatio float64             `yaml:"retry_budget_ratio"`
}

// AttemptBudgetConfig bounds the complete outbound execution graph of one
// inbound request, including provider retries, redirects, failover, and hedges.
type AttemptBudgetConfig struct {
	MaxAttempts       int           `yaml:"max_attempts"`
	RequestDeadline   time.Duration `yaml:"request_deadline"`
	StreamIdleTimeout time.Duration `yaml:"stream_idle_timeout"`
}

// ShedConfig limits how many requests run at the same time.
type ShedConfig struct {
	Enabled                bool `yaml:"enabled"`
	GlobalMaxInflight      int  `yaml:"global_max_inflight"`
	PerProviderMaxInflight int  `yaml:"per_provider_max_inflight"`
}

// BreakerConfig sets when a circuit opens and closes. Every model of a provider
// has a circuit, and so has the connection to the provider.
type BreakerConfig struct {
	ErrorRate      float64       `yaml:"error_rate"`
	MinSamples     int           `yaml:"min_samples"`
	OpenFor        time.Duration `yaml:"open_for"`
	HalfOpenProbes int           `yaml:"half_open_probes"`
}

// IdempotencyConfig controls how long a stored response can be replayed.
type IdempotencyConfig struct {
	Enabled bool          `yaml:"enabled"`
	TTL     time.Duration `yaml:"ttl"`
}

func defaultReliability() ReliabilityConfig {
	return ReliabilityConfig{
		Breaker: BreakerConfig{
			ErrorRate:      0.5,
			MinSamples:     20,
			OpenFor:        30 * time.Second,
			HalfOpenProbes: 3,
		},
		Idempotency: IdempotencyConfig{Enabled: true, TTL: 24 * time.Hour},
		AttemptBudget: AttemptBudgetConfig{
			MaxAttempts:       16,
			RequestDeadline:   15 * time.Minute,
			StreamIdleTimeout: 90 * time.Second,
		},
		RetryBudgetRatio: 0.2,
	}
}
