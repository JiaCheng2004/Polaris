package config

import (
	"math"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
)

func validateStore(s section, store StoreConfig) {
	s.oneOf("driver", store.Driver, "sqlite", "postgres")
	s.check(store.DSN != "", "dsn", "is required")
	s.positive("max_connections", int64(store.MaxConnections))
	s.check(store.MaxConnections <= math.MaxInt32, "max_connections", "must not exceed %d", math.MaxInt32)
	for key, days := range map[string]int{
		"log_retention_days":   store.LogRetentionDays,
		"audit_retention_days": store.AuditRetentionDays,
	} {
		s.positive(key, int64(days))
		s.check(days <= MaxRetentionDays, key, "must not exceed %d", MaxRetentionDays)
	}
	s.positive("log_buffer_size", int64(store.LogBufferSize))
	s.positive("log_flush_interval", int64(store.LogFlushInterval))
}

func validateCache(s section, cache CacheConfig) {
	s.oneOf("driver", cache.Driver, "memory", "redis", "valkey")
	s.check(cache.Driver == "memory" || cache.URL != "", "url", "is required when a Valkey-compatible cache is configured")
	validateCacheTLS(s, cache)
	if cache.RateLimit.FailMode != "" {
		s.oneOf("rate_limit.fail_mode", cache.RateLimit.FailMode, "open", "closed")
	}
	// An empty default would leave every key without a limit of its own unlimited,
	// for example because a referenced variable is not set.
	s.check(!cache.RateLimit.Enabled || cache.RateLimit.Default != "", "rate_limit.default", "is required when rate limiting is enabled")
	validateRateLimit(s, "rate_limit.default", cache.RateLimit.Default)
	validateResponseCache(s.at("response_cache"), cache.ResponseCache)
}

func validateCacheTLS(s section, cache CacheConfig) {
	if cache.TLS == (CacheTLSConfig{}) {
		return
	}
	s.check(cache.Driver == "redis" || cache.Driver == "valkey", "tls", "requires cache.driver=redis or valkey")
	address, err := url.Parse(cache.URL)
	s.check(err == nil && strings.EqualFold(address.Scheme, "rediss"), "tls", "requires a rediss:// cache.url")

	s = s.at("tls")
	for key, path := range map[string]string{
		"ca_file":   cache.TLS.CAFile,
		"cert_file": cache.TLS.CertFile,
		"key_file":  cache.TLS.KeyFile,
	} {
		s.check(len(path) <= 4096, key, "must not exceed 4096 bytes")
	}
	validateTLSServerName(s, cache.TLS.ServerName)
	s.check((cache.TLS.CertFile == "") == (cache.TLS.KeyFile == ""), "cert_file", "and key_file must be configured together")
}

// validateTLSServerName checks an optional name that a server certificate must
// carry.
func validateTLSServerName(s section, name string) {
	s.check(name == "" || validTLSServerName(name), "server_name", "must be a DNS name or IP address without a scheme or port")
}

func validTLSServerName(name string) bool {
	if net.ParseIP(name) != nil {
		return true
	}
	if len(name) > 253 {
		return false
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(name, "."), ".") {
		if !dnsLabelPattern.MatchString(label) {
			return false
		}
	}
	return true
}

func validateResponseCache(s section, cache ResponseCache) {
	if cache.Enabled {
		s.check(cache.TTL >= time.Second, "ttl", "must be at least one second when response caching is enabled")
		s.check(cache.MaxEntriesPerModel > 0, "max_entries_per_model", "must be positive when response caching is enabled")
	} else {
		s.notNegative("ttl", int64(cache.TTL))
		s.notNegative("max_entries_per_model", int64(cache.MaxEntriesPerModel))
	}
	s.check(cache.SimilarityThreshold >= 0 && cache.SimilarityThreshold <= 1, "similarity_threshold", "must be between 0 and 1")
	if semantic := cache.Semantic; semantic.Enabled {
		s := s.at("semantic")
		s.check(cache.Enabled, "enabled", "requires cache.response_cache.enabled=true")
		s.check(strings.Contains(semantic.EmbeddingModel, "/"), "embedding_model", "must be a canonical provider/model id")
		s.check(semantic.MaxTurns > 0, "max_turns", "must be positive when semantic caching is enabled")
		s.check(semantic.MaxTemperature >= 0 && semantic.MaxTemperature <= 2, "max_temperature", "must be between 0 and 2")
	}
}

func validatePricing(s section, pricing PricingConfig) {
	s.notNegative("reload_interval_seconds", int64(pricing.ReloadIntervalSeconds))
	if pricing.File == "" {
		return
	}
	info, err := os.Stat(pricing.File)
	if err != nil {
		s.check(false, "file", "must be readable: %v", err)
		return
	}
	s.check(!info.IsDir(), "file", "must be a file, not a directory")
}

func validateManifests(s section, manifests ProviderManifestConfig) {
	age := manifests.MaxEvidenceAge
	s.check(age == 0 || (age >= time.Hour && age <= 365*24*time.Hour), "max_evidence_age", "must be zero or between one hour and one year")
	if manifests.Enabled {
		validateManifestDirectory(s, manifests.Directory)
	}
	for provider, context := range manifests.Contexts {
		s.check(provider != "", "contexts", "must not contain an empty provider name")
		s.check(context.Deployment != "" || context.Region != "", join("contexts", provider), "must set deployment or region")
	}
	for model, digest := range manifests.ModelDigests {
		s.check(strings.Contains(model, "/"), join("model_digests", model), "must be named by a canonical provider/model id")
		s.check(digest != "", join("model_digests", model), "must not be empty")
	}
}

func validateManifestDirectory(s section, directory string) {
	if directory == "" {
		s.check(false, "directory", "is required when provider_manifests.enabled=true")
		return
	}
	info, err := os.Stat(directory)
	if err != nil {
		s.check(false, "directory", "must be readable: %v", err)
		return
	}
	s.check(info.IsDir(), "directory", "must be a directory")
}
