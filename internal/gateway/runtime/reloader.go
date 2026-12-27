package runtime

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
)

// Reloader replaces the running configuration and prices. If anything is wrong
// with the new ones, the gateway keeps what it has.
type Reloader struct {
	Path        string // of the configuration
	Options     config.LoadOptions
	Holder      *Holder
	Reliability *reliability.Manager // optional
	LogLevel    *slog.LevelVar       // optional
	Logger      *slog.Logger

	mu sync.Mutex // held while something is replaced, so that a reload cannot bring back older prices
}

// Reload reads the configuration and the prices again.
func (r *Reloader) Reload() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	next, warnings, err := config.LoadWithOptions(r.Path, r.Options)
	if err != nil {
		return err
	}
	current := r.Holder.Current()
	if err := validateReloadable(current.Config, next, time.Now()); err != nil {
		return err
	}
	registry, registryWarnings, err := provider.New(next)
	if err != nil {
		return err
	}
	if !current.Registry.SameConnections(registry) {
		return errors.New("the contents of a provider's credentials file have changed; keep the previous file in place and restart in a controlled way")
	}
	prices, err := pricing.Load(next.Pricing.File)
	if err != nil {
		return err
	}
	if err := ValidatePrices(next, registry, prices); err != nil {
		return err
	}
	for _, warning := range append(warnings, registryWarnings...) {
		r.Logger.Warn("config warning", "warning", warning)
	}

	r.Holder.SwapWithPricing(next, registry, prices)
	if r.LogLevel != nil {
		r.LogLevel.Set(LogLevel(next.Observability.Logging.Level))
	}
	if r.Reliability != nil {
		r.Reliability.Reconfigure(ReliabilityConfig(next))
	}
	return nil
}

// SetPrices publishes prices that the current configuration can be billed with.
func (r *Reloader) SetPrices(prices *pricing.Catalog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	current := r.Holder.Current()
	if err := ValidatePrices(current.Config, current.Registry, prices); err != nil {
		return err
	}
	r.Holder.SwapPricing(prices)
	return nil
}

// validateReloadable refuses changes that need a restart: of settings that
// servers, pools and exporters were built with, and of the connections and keys
// that stored files, jobs and sessions depend on.
func validateReloadable(current, next *config.Config, now time.Time) error {
	var problems []error
	keep := func(same bool, format string, arguments ...any) {
		if !same {
			problems = append(problems, fmt.Errorf(format, arguments...))
		}
	}

	keep(current.Deployment == next.Deployment, "runtime.deployment cannot change without a restart")
	keep(reflect.DeepEqual(current.Server, next.Server), "runtime.server cannot change without a restart")
	keep(current.Auth.Mode == next.Auth.Mode, "runtime.auth.mode cannot change without a restart")
	if current.Auth.Mode == config.AuthModeProject {
		keep(reflect.DeepEqual(current.Auth.APIKeys, next.Auth.APIKeys), "runtime.auth.api_keys (the peppers) cannot change without a restart")
	}
	keep(current.Security.DangerouslyAllowInsecureDependencyTransport == next.Security.DangerouslyAllowInsecureDependencyTransport,
		"runtime.security.dangerously_allow_insecure_dependency_transport cannot change without a restart")
	keep(current.Store == next.Store, "runtime.store cannot change without a restart")
	keep(current.Cache.Driver == next.Cache.Driver && current.Cache.URL == next.Cache.URL && current.Cache.TLS == next.Cache.TLS,
		"runtime.cache.driver, url and tls cannot change without a restart")
	keep(current.Pricing.File == next.Pricing.File && current.Pricing.ReloadIntervalSeconds == next.Pricing.ReloadIntervalSeconds,
		"runtime.pricing.file and reload_interval_seconds cannot change without a restart")
	keep(reflect.DeepEqual(current.MCP.Auth, next.MCP.Auth) && reflect.DeepEqual(current.MCP.OAuth, next.MCP.OAuth),
		"runtime.mcp.auth and oauth cannot change without a restart")

	was, is := current.Observability, next.Observability
	keep(was.Logging.Format == is.Logging.Format, "runtime.observability.logging.format cannot change without a restart")
	keep(was.Metrics.Path == is.Metrics.Path, "runtime.observability.metrics.path cannot change without a restart")
	keep(was.Metrics.ListenAddress == is.Metrics.ListenAddress, "runtime.observability.metrics.listen_address cannot change without a restart")
	keep(was.Audit.Enabled == is.Audit.Enabled, "runtime.observability.audit.enabled cannot change without a restart")
	keep(reflect.DeepEqual(was.Traces, is.Traces), "runtime.observability.traces cannot change without a restart")

	keep(retains(next.Security.TokenSigning.Keys, current.Security.TokenSigning.Keys),
		"runtime.security.token_signing must keep every key until a restart; tokens that were signed with it are still in use")
	keep(retains(next.Files.Lifecycle.Keys, current.Files.Lifecycle.Keys),
		"runtime.files.lifecycle must keep every key until no stored file needs it")
	keep(reflect.DeepEqual(fileStores(current.Files.Storage), fileStores(next.Files.Storage)),
		"the file stores of runtime.files.storage cannot change without a restart")

	for name, was := range current.Providers {
		is, exists := next.Providers[name]
		if !exists {
			keep(false, "provider %s cannot be removed without a restart", name)
			continue
		}
		keep(was.ProviderConnection == is.ProviderConnection, "the connection of provider %s cannot change without a controlled restart that retains the previous one", name)
		keep(reflect.DeepEqual(was.CleanupAuthorities, is.CleanupAuthorities), "the cleanup authorities of provider %s cannot change without a restart", name)
		keep(reflect.DeepEqual(unexpired(was.RuntimeAuthorities, now), unexpired(is.RuntimeAuthorities, now)),
			"the runtime authorities of provider %s cannot change without a rolling restart", name)
	}
	for name := range next.Providers {
		_, exists := current.Providers[name]
		keep(exists, "provider %s cannot be added without a restart", name)
	}
	return errors.Join(problems...)
}

// fileStores returns where files are stored now and where they were before.
func fileStores(storage config.FileStorageConfig) []config.FileStorageAuthorityConfig {
	active := config.FileStorageAuthorityConfig{
		BlobStore: storage.BlobStore, DeploymentID: storage.DeploymentID, DiskPath: storage.DiskPath, S3: storage.S3,
	}
	return append([]config.FileStorageAuthorityConfig{active}, storage.RetainedAuthorities...)
}

// retains reports whether keys has everything that current has.
func retains(keys, current map[string]string) bool {
	for id, key := range current {
		if keys[id] != key {
			return false
		}
	}
	return true
}

// unexpired drops the authorities whose retention is over, as loading does. They
// were there when the gateway started.
func unexpired(authorities []config.ProviderRuntimeAuthorityConfig, now time.Time) []config.ProviderRuntimeAuthorityConfig {
	var kept []config.ProviderRuntimeAuthorityConfig
	for _, authority := range authorities {
		if !authority.Expired(now) {
			kept = append(kept, authority)
		}
	}
	return kept
}

// LogLevel translates a configured level.
func LogLevel(name string) slog.Level {
	switch strings.ToLower(name) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
