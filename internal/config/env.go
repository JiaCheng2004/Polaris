package config

import (
	"os"
	"reflect"
	"strings"
)

// environmentOverrides maps the variables that replace a setting to the path of
// that setting. An empty variable counts as not set.
var environmentOverrides = map[string]string{ //nolint:gosec // names of settings, not their values
	"POLARIS_HOST":                         "runtime.server.host",
	"POLARIS_PORT":                         "runtime.server.port",
	"POLARIS_MAX_BODY_BYTES":               "runtime.server.max_body_bytes",
	"POLARIS_LOG_LEVEL":                    "runtime.observability.logging.level",
	"POLARIS_METRICS_LISTEN_ADDRESS":       "runtime.observability.metrics.listen_address",
	"POLARIS_AUTH_MODE":                    "runtime.auth.mode",
	"POLARIS_DEPLOYMENT_PROFILE":           "runtime.deployment.profile",
	"POLARIS_ENVIRONMENT":                  "runtime.deployment.environment",
	"POLARIS_API_KEY_ACTIVE_PEPPER_ID":     "runtime.auth.api_keys.active_pepper_id",
	"POLARIS_TOKEN_SIGNING_ACTIVE_KEY_ID":  "runtime.security.token_signing.active_key_id",
	"POLARIS_BOOTSTRAP_ADMIN_KEY_HASH":     "runtime.auth.bootstrap_admin_key_hash",
	"POLARIS_EXTERNAL_AUTH_PROVIDER":       "runtime.auth.external.provider",
	"POLARIS_EXTERNAL_AUTH_SECRET":         "runtime.auth.external.shared_secret",
	"POLARIS_EXTERNAL_AUTH_MAX_CLOCK_SKEW": "runtime.auth.external.max_clock_skew",
	"POLARIS_STORE_DRIVER":                 "runtime.store.driver",
	"POLARIS_STORE_DSN":                    "runtime.store.dsn",
	"POLARIS_CACHE_DRIVER":                 "runtime.cache.driver",
	"POLARIS_CACHE_URL":                    "runtime.cache.url",
	"POLARIS_FILES_ENABLED":                "runtime.files.enabled",
	"POLARIS_FILES_MAX_UPLOAD_BYTES":       "runtime.files.ingestion.max_upload_bytes",
	"POLARIS_FILES_BLOB_STORE":             "runtime.files.storage.blob_store",
	"POLARIS_FILES_DISK_PATH":              "runtime.files.storage.disk_path",
	"POLARIS_OTEL_ENDPOINT":                "runtime.observability.traces.endpoint",
	"POLARIS_OTEL_SERVICE_NAME":            "runtime.observability.traces.service_name",
	"POLARIS_OTEL_INSECURE":                "runtime.observability.traces.insecure",
	"POLARIS_OTEL_SAMPLE_RATIO":            "runtime.observability.traces.sample_ratio",
}

// applyEnvironment replaces settings with the POLARIS_* variables that are set.
func applyEnvironment(cfg *Config, report *report) {
	for name, path := range environmentOverrides {
		text := strings.TrimSpace(os.Getenv(name))
		if text == "" {
			continue
		}
		at := position{file: name}
		if err := setScalar(settingAt(cfg, path), &node{text: text}); err != nil {
			report.fail(path, at, "%v", err)
			continue
		}
		report.place(path, at)
	}
	apiKeys, signing := &cfg.Auth.APIKeys, &cfg.Security.TokenSigning
	applySecret(report, "POLARIS_API_KEY_PEPPER", "runtime.auth.api_keys.peppers", &apiKeys.ActivePepperID, apiKeys.Peppers)
	applySecret(report, "POLARIS_TOKEN_SIGNING_KEY", "runtime.security.token_signing.keys", &signing.ActiveKeyID, signing.Keys)
}

// applySecret stores the secret in a variable as the active key of a key ring.
func applySecret(report *report, variable, path string, activeID *string, keys map[string]string) {
	secret := strings.TrimSpace(os.Getenv(variable))
	if secret == "" {
		return
	}
	if *activeID == "" {
		*activeID = "primary"
	}
	keys[*activeID] = secret
	report.place(join(path, *activeID), position{file: variable})
}

// settingAt returns the field of cfg that the setting at path is read into.
func settingAt(cfg *Config, path string) reflect.Value {
	value := reflect.ValueOf(cfg).Elem()
	keys := keysOf(value.Type())
	for name := range strings.SplitSeq(path, ".") {
		keys = keys.nested[name]
		if keys.field == nil {
			continue
		}
		value = value.FieldByIndex(keys.field)
		if value.Kind() == reflect.Struct {
			keys = keysOf(value.Type())
		}
	}
	return value
}
