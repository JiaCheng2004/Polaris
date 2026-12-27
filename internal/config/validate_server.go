package config

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func validateServer(s section, server ServerConfig) {
	s.check(server.Host != "", "host", "is required")
	s.check(server.Port >= 1 && server.Port <= 65535, "port", "must be between 1 and 65535, got %d", server.Port)
	s.positive("read_timeout", int64(server.ReadTimeout))
	s.positive("read_header_timeout", int64(server.ReadHeaderTimeout))
	s.positive("write_timeout", int64(server.WriteTimeout))
	s.positive("shutdown_timeout", int64(server.ShutdownTimeout))
	s.check(server.DrainDelay >= 0 && server.DrainDelay < server.ShutdownTimeout,
		"drain_delay", "must not be negative and must be shorter than shutdown_timeout, of which it is a part")
	s.notNegative("idle_timeout", int64(server.IdleTimeout))
	s.positive("max_body_bytes", server.MaxBodyBytes)
	s.positive("max_header_bytes", int64(server.MaxHeaderBytes))
	if server.CORS.Enabled {
		validateCORS(s.at("cors"), server.CORS)
	}
}

func validateCORS(s section, cors CORSConfig) {
	required := func(key string, values []string) {
		s.check(len(values) > 0, key, "must not be empty when cors is enabled")
		s.noBlanks(key, values)
	}
	required("allowed_origins", cors.AllowedOrigins)
	required("allowed_methods", cors.AllowedMethods)
	required("allowed_headers", cors.AllowedHeaders)
	s.noBlanks("exposed_headers", cors.ExposedHeaders)
	s.notNegative("max_age", int64(cors.MaxAge))
	s.check(!cors.AllowCredentials || !slices.Contains(cors.AllowedOrigins, "*"),
		"allow_credentials", "cannot be true when allowed_origins contains *")
}

// plainPath matches paths without the characters that mean something in routes.
var plainPath = regexp.MustCompile(`^(/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)+$`)

func validateObservability(s section, observability ObservabilityConfig) {
	path := observability.Metrics.Path
	s.check(plainPath.MatchString(path), "metrics.path", "must be a path such as /metrics, of letters, digits, and . _ ~ -")
	first, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	s.check(!slices.Contains([]string{"health", "ready", "v1", "mcp"}, first), "metrics.path", "must not begin with /%s, which Polaris uses itself", first)
	if observability.Metrics.ListenAddress != "" {
		if err := checkListenAddress(observability.Metrics.ListenAddress); err != nil {
			s.check(false, "metrics.listen_address", "%v", err)
		}
	}
	logging := observability.Logging
	if logging.Level != "" {
		s.oneOf("logging.level", strings.ToLower(logging.Level), "debug", "info", "warn", "error")
	}
	s.oneOf("logging.format", strings.ToLower(logging.Format), "json", "text")
	validateTraces(s.at("traces"), observability.Traces)
}

func checkListenAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return errors.New("must be a host:port address with an explicit host")
	}
	if number, err := strconv.Atoi(port); err != nil || number < 1 || number > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	return nil
}

func validateTraces(s section, traces TracesConfig) {
	s.check(traces.SampleRatio >= 0 && traces.SampleRatio <= 1, "sample_ratio", "must be between 0 and 1")
	if !traces.Enabled {
		return
	}
	s.check(traces.ServiceName != "", "service_name", "is required when traces are enabled")
	if traces.Endpoint == "" {
		s.check(false, "endpoint", "is required when traces are enabled")
		return
	}
	endpoint, err := url.Parse(traces.Endpoint)
	switch {
	case err != nil || !endpoint.IsAbs() || endpoint.Hostname() == "":
		s.check(false, "endpoint", "must be an absolute http:// or https:// URL with a host")
	case endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "":
		s.check(false, "endpoint", "must not contain userinfo, a query, or a fragment")
	case traces.Insecure:
		s.check(strings.EqualFold(endpoint.Scheme, "http"), "insecure", "is true, which requires an http:// endpoint")
	default:
		s.check(strings.EqualFold(endpoint.Scheme, "https"), "insecure", "is false, which requires an https:// endpoint")
	}
}

// recordingTime is what a request that ends at its deadline needs to record how it ended.
const recordingTime = time.Minute

// validateHolds checks that everything a request takes outlasts it. The maintenance or
// another request would take it away otherwise, while the request still runs. No realtime
// session lasts longer than a request.
func validateHolds(s section, cfg *Config) {
	shortest := cfg.Reliability.AttemptBudget.RequestDeadline + recordingTime
	outlasts := func(used bool, key string, duration time.Duration) {
		s.check(!used || duration >= shortest, key,
			"must be at least %s, which is reliability.attempt_budget.request_deadline and %s", shortest, recordingTime)
	}
	outlasts(cfg.Deployment.Profile == DeploymentProduction, "control_plane.admission.hold_duration", cfg.ControlPlane.Admission.HoldDuration)
	outlasts(cfg.Reliability.Idempotency.Enabled, "reliability.idempotency.ttl", cfg.Reliability.Idempotency.TTL)
	outlasts(cfg.Files.Enabled, "files.lifecycle.upload_grace_period", cfg.Files.Lifecycle.UploadGracePeriod)
}

func validateReliability(s section, reliability ReliabilityConfig) {
	idempotency := reliability.Idempotency
	s.check(idempotency.TTL >= 0 && idempotency.TTL <= 30*24*time.Hour, "idempotency.ttl", "must be between zero and 30 days")
	s.check(reliability.RetryBudgetRatio > 0 && reliability.RetryBudgetRatio <= 1,
		"retry_budget_ratio", "must be greater than zero and at most one")

	budget := reliability.AttemptBudget
	s.check(budget.MaxAttempts >= 1 && budget.MaxAttempts <= 32, "attempt_budget.max_attempts", "must be between one and 32")
	s.check(budget.RequestDeadline >= time.Second && budget.RequestDeadline <= 24*time.Hour,
		"attempt_budget.request_deadline", "must be between one second and 24 hours")
	s.check(budget.StreamIdleTimeout >= time.Second && budget.StreamIdleTimeout <= 10*time.Minute,
		"attempt_budget.stream_idle_timeout", "must be between one second and 10 minutes")

	shed := reliability.Shed
	s.notNegative("shed.global_max_inflight", int64(shed.GlobalMaxInflight))
	s.notNegative("shed.per_provider_max_inflight", int64(shed.PerProviderMaxInflight))
	s.check(!shed.Enabled || shed.GlobalMaxInflight != 0 || shed.PerProviderMaxInflight != 0,
		"shed.enabled", "requires a positive global or per-provider in-flight limit")

	breaker := reliability.Breaker
	s.check(breaker.ErrorRate >= 0 && breaker.ErrorRate <= 1, "breaker_defaults.error_rate", "must be between zero and one")
	s.notNegative("breaker_defaults.min_samples", int64(breaker.MinSamples))
	s.notNegative("breaker_defaults.open_for", int64(breaker.OpenFor))
	s.notNegative("breaker_defaults.half_open_probes", int64(breaker.HalfOpenProbes))
}
