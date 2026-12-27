package config

import (
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// validateProduction checks what the production profile requires on top of the
// general rules: durable and authenticated dependencies, TLS, and finite limits.
func validateProduction(s section, cfg *Config) {
	required := func(ok bool, key, value string) { s.check(ok, key, "must be %s in production", value) }
	enabled := func(on bool, key string) { required(on, key, "true") }

	required(cfg.Auth.Mode == AuthModeProject, "auth.mode", "project")
	enabled(cfg.ControlPlane.Enabled, "control_plane.enabled")
	enabled(cfg.Observability.Audit.Enabled, "observability.audit.enabled")
	enabled(cfg.Pricing.FailOnMissing, "pricing.fail_on_missing")
	enabled(cfg.Manifests.Enabled, "provider_manifests.enabled")
	required(!cfg.Manifests.AllowDeprecated, "provider_manifests.allow_deprecated", "false")
	enabled(cfg.Reliability.Idempotency.Enabled, "reliability.idempotency.enabled")
	enabled(cfg.Reliability.Shed.Enabled, "reliability.shed.enabled")
	required(cfg.Reliability.Shed.GlobalMaxInflight > 0, "reliability.shed.global_max_inflight", "positive")
	required(cfg.Reliability.Shed.PerProviderMaxInflight > 0, "reliability.shed.per_provider_max_inflight", "positive")
	enabled(cfg.Cache.RateLimit.Enabled, "cache.rate_limit.enabled")
	required(cfg.Cache.RateLimit.FailMode == "closed", "cache.rate_limit.fail_mode", "closed")
	s.check(!cfg.Cache.ResponseCache.Semantic.Enabled, "cache.response_cache.semantic.enabled",
		"is unavailable in production until embedding lookups participate in project admission and usage accounting")
	s.check(!cfg.Tools.Enabled, "tools.enabled", "is unavailable in production until tenant-scoped persistence is enabled")
	s.check(!cfg.MCP.Enabled, "mcp.enabled", "is unavailable in production until tenant-scoped persistence is enabled")

	validateProductionDependencies(s, cfg)
	validateProductionMetrics(s, cfg)
	validateProductionAdmission(s.at("control_plane.admission"), cfg)
	if cfg.Files.Enabled {
		validateProductionFiles(s.at("files"), cfg.Files)
	}
}

func validateProductionDependencies(s section, cfg *Config) {
	s.check(cfg.Store.Driver == "postgres", "store.driver", "must be postgres in production")
	s.check(cfg.Cache.Driver == "valkey", "cache.driver", "must be valkey in production")
	if cfg.Security.DangerouslyAllowInsecureDependencyTransport {
		return
	}
	if cfg.Store.Driver == "postgres" {
		if err := checkPostgresTLS(cfg.Store.DSN); err != nil {
			s.check(false, "store.dsn", "%v", err)
		}
	}
	if cfg.Cache.Driver == "valkey" {
		if err := checkValkeyTLS(cfg.Cache.URL); err != nil {
			s.check(false, "cache.url", "%v", err)
		}
	}
	s.check(!cfg.Observability.Traces.Enabled || !cfg.Observability.Traces.Insecure, "observability.traces.insecure", "must be false in production")
	if cfg.Files.Enabled {
		for index, scheme := range cfg.Files.SSRF.AllowedSchemes {
			s.check(!strings.EqualFold(scheme, "http"), item("files.ssrf.allowed_schemes", index), "must be https in production")
		}
	}
}

func validateProductionMetrics(s section, cfg *Config) {
	const key = "observability.metrics.listen_address"
	address := cfg.Observability.Metrics.ListenAddress
	if address == "" {
		s.check(false, key, "is required in production")
		return
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return // reported by the general rules
	}
	host = normalizeHost(host)
	ip := net.ParseIP(host)
	s.check(host == "localhost" || ip.IsLoopback() || ip.IsPrivate(), key, "must bind a loopback or private IP address in production")
	public := normalizeHost(cfg.Server.Host)
	samePort := port == strconv.Itoa(cfg.Server.Port)
	s.check(!samePort || (public != host && !net.ParseIP(public).IsUnspecified()), key, "must be distinct from the public server listener in production")
}

func validateProductionAdmission(s section, cfg *Config) {
	admission := cfg.ControlPlane.Admission
	s.check(admission.DefaultReservationNanos > 0, "default_reservation_nanos", "must be positive in production")
}

func validateProductionFiles(s section, files FilesConfig) {
	storage, lifecycle := files.Storage, files.Lifecycle
	s.check(storage.BlobStore == "s3", "storage.blob_store", "must be s3 in production")
	s.check(storage.InlineMaxBytes == 0, "storage.inline_max_bytes", "must be 0 in production, so that PostgreSQL never stores file payloads")
	s.check(storage.MaxProjectBytes > 0, "storage.max_project_bytes", "must be positive in production")
	s.check(storage.MaxProjectFiles > 0, "storage.max_project_files", "must be positive in production")
	s.check(storage.MaxStagedBytes > 0, "storage.max_staged_bytes_per_project", "must be positive in production")
	s.check(lifecycle.DefaultTTL > 0, "lifecycle.default_ttl", "must be positive in production")
	s.check(lifecycle.MaxTTL > 0, "lifecycle.max_ttl", "must be positive in production")
	s.check(lifecycle.Keys[lifecycle.ActiveKeyID] != DefaultEvaluationFileLifecycleKey,
		"lifecycle.keys", "must replace the evaluation-only default in production")
}

func checkPostgresTLS(dsn string) error {
	parsed, err := pgconn.ParseConfig(dsn)
	if err != nil {
		// The parser's error may include the DSN and its password.
		return errors.New("is not a valid PostgreSQL connection string, or a certificate file that it names cannot be read")
	}
	verified := func(host string, config *tls.Config) bool {
		return config != nil && !config.InsecureSkipVerify && host != "" && config.ServerName != ""
	}
	if !verified(parsed.Host, parsed.TLSConfig) {
		return errors.New("must use PostgreSQL sslmode=verify-full with a trusted root certificate and server-name verification in production")
	}
	for _, fallback := range parsed.Fallbacks {
		if fallback == nil || !verified(fallback.Host, fallback.TLSConfig) {
			return errors.New("must not contain a plaintext or non-verifying PostgreSQL fallback in production")
		}
	}
	return nil
}

func checkValkeyTLS(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(parsed.Scheme, "rediss") || parsed.Hostname() == "" {
		return errors.New("must use an authenticated rediss:// URL in production")
	}
	if password, _ := parsed.User.Password(); password == "" {
		return errors.New("must include a non-empty Valkey password in production")
	}
	for _, value := range parsed.Query()["skip_verify"] {
		if skip, err := strconv.ParseBool(value); err != nil || skip {
			return errors.New("must not disable TLS certificate verification in production")
		}
	}
	return nil
}
