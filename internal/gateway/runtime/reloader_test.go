package runtime

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
)

const testConfiguration = `version: 3
runtime:
  auth: {mode: static, static_keys: [{name: default, key_hash: "sha256:test", rate_limit: 1/min, allowed_models: ["*"]}]}
  store: {driver: sqlite, dsn: ./polaris.db}
  cache: {driver: memory, rate_limit: {enabled: true, default: 1/min}}
providers:
  openai:
    credentials: {api_key: sk-openai}
    models: {use: [test-one, test-two], overrides: {test-one: {modality: chat, max_output_tokens: 4096}, test-two: {modality: chat, max_output_tokens: 4096}}}
routing:
  aliases: {default-chat: openai/test-one}
`

// testReloader starts with the given configuration. The returned function edits
// the file by replacing text in it.
func testReloader(t *testing.T, configuration string) (*Reloader, *bytes.Buffer, func(before, after string)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "polaris.yaml")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(configuration)
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	reloader := &Reloader{
		Path:     path,
		Holder:   NewHolder(cfg, registryFor(t, cfg)),
		LogLevel: new(slog.LevelVar),
		Logger:   slog.New(slog.NewTextHandler(&log, nil)),
	}
	return reloader, &log, func(before, after string) {
		t.Helper()
		if strings.Count(configuration, before) != 1 {
			t.Fatalf("the configuration does not have %q once", before)
		}
		configuration = strings.Replace(configuration, before, after, 1)
		write(configuration)
	}
}

func TestReload(t *testing.T) {
	reloader, log, edit := testReloader(t, testConfiguration)
	reloader.Reliability = reliability.NewManager(reliability.Config{}, nil)
	before := reloader.Holder.Current()

	edit("default-chat: openai/test-one}", "default-chat: openai/test-two}\n  fallbacks: [{from: openai/test-one, to: [openai/test-two]}]\n  selectors: {quick: {modality: chat, prefer: [openai/missing, openai/test-two]}}")
	edit("default: 1/min", "default: 3/min")
	edit("rate_limit: 1/min", "rate_limit: 5/min")
	edit("runtime:\n", "runtime:\n  observability: {logging: {level: debug}}\n  reliability: {shed: {enabled: true, global_max_inflight: 1}}\n")
	if err := reloader.Reload(); err != nil {
		t.Fatal(err)
	}

	after := reloader.Holder.Current()
	if after.Config.Cache.RateLimit.Default != "3/min" || after.StaticKeys["sha256:test"].RateLimit != "5/min" {
		t.Errorf("rate limits = %q, %q", after.Config.Cache.RateLimit.Default, after.StaticKeys["sha256:test"].RateLimit)
	}
	for name, want := range map[string]string{"default-chat": "openai/test-two", "quick": "openai/test-two"} {
		if resolution, err := after.Registry.Resolve(name, modality.ModalityChat, nil); err != nil || resolution.Model.ID != want {
			t.Errorf("Resolve(%s) = %s, %v, want %s", name, resolution.Model.ID, err, want)
		}
	}
	one, _ := after.Registry.Resolve("openai/test-one", modality.ModalityChat, nil)
	if fallbacks := after.Registry.Fallbacks(one); len(fallbacks) != 1 || fallbacks[0] != "openai/test-two" {
		t.Errorf("fallbacks = %q", fallbacks)
	}
	if reloader.LogLevel.Level() != slog.LevelDebug {
		t.Errorf("log level = %s", reloader.LogLevel.Level())
	}
	release, admitted := reloader.Reliability.AdmitGlobal()
	defer release()
	if _, second := reloader.Reliability.AdmitGlobal(); !admitted || second {
		t.Error("the new limit of concurrent requests does not apply")
	}
	if !strings.Contains(log.String(), "openai/missing") {
		t.Errorf("the log does not warn about the missing model: %s", log)
	}
	if resolution, _ := before.Registry.Resolve("default-chat", modality.ModalityChat, nil); resolution.Model.ID != "openai/test-one" {
		t.Error("the reload changed the snapshot of running requests")
	}
}

func TestReloadKeepsWhatWorks(t *testing.T) {
	for name, change := range map[string]struct{ old, new, problem string }{
		"invalid file":    {"version: 3", "version: [", "polaris.yaml"},
		"invalid setting": {"default: 1/min", "default: sometimes", "sometimes"},
		"another store":   {"./polaris.db", "./other.db", "runtime.store cannot change"},
		"another account": {"sk-openai", "sk-other", "connection of provider openai cannot change"},
		"no price file":   {"runtime:\n", "runtime:\n  pricing: {file: ./missing.yaml}\n", "missing.yaml"},
		"unknown tier":    {"providers:\n  openai:\n", "providers:\n  openai:\n    billing: {tier: flex}\n", `tier "flex"`},
	} {
		t.Run(name, func(t *testing.T) {
			reloader, _, edit := testReloader(t, testConfiguration)
			if name == "no price file" {
				edited := *reloader.Holder.Current().Config
				edited.Pricing.File = filepath.Join(filepath.Dir(reloader.Path), "missing.yaml")
				reloader.Holder.Swap(&edited, reloader.Holder.Current().Registry)
				change.new = strings.Replace(change.new, "./missing.yaml", edited.Pricing.File, 1)
			}
			before := reloader.Holder.Current()
			edit(change.old, change.new)
			if err := reloader.Reload(); err == nil || !strings.Contains(err.Error(), change.problem) {
				t.Errorf("Reload() error = %v, want %q", err, change.problem)
			}
			if reloader.Holder.Current() != before {
				t.Error("the failed reload changed the snapshot")
			}
		})
	}
}

func TestReloadKeepsTheCommandLine(t *testing.T) {
	reloader, _, edit := testReloader(t, testConfiguration+"# end\n")
	current := *reloader.Holder.Current().Config
	current.Server.Port = 9999
	reloader.Holder.Swap(&current, reloader.Holder.Current().Registry)
	reloader.Options = config.LoadOptions{Port: 9999, LogLevel: "error", Lenient: true}
	edit("# end", "unknown_section: 1")
	if err := reloader.Reload(); err != nil {
		t.Fatal(err)
	}
	if cfg := reloader.Holder.Current().Config; cfg.Server.Port != 9999 || reloader.LogLevel.Level() != slog.LevelError {
		t.Errorf("port = %d, log level = %s", cfg.Server.Port, reloader.LogLevel.Level())
	}
}

func TestReloadNoticesReplacedCredentials(t *testing.T) {
	directory := t.TempDir()
	token, credentials := filepath.Join(directory, "token"), filepath.Join(directory, "vertex.json")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	account := func(project string) string {
		text, err := json.Marshal(map[string]any{
			"type": "external_account", "subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
			"audience":  "//iam.googleapis.com/projects/" + project + "/locations/global/workloadIdentityPools/pool/providers/provider",
			"token_url": "https://sts.googleapis.com/v1/token", "credential_source": map[string]string{"file": token},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	write(token, "subject-token")
	write(credentials, account("1"))
	reloader, _, _ := testReloader(t, `version: 3
runtime: {auth: {mode: none}, store: {driver: sqlite, dsn: ./polaris.db}}
providers:
  google-vertex:
    credentials: {project_id: project, location: us-central1, credentials_file: `+credentials+`}
    models: {use: [film], overrides: {film: {modality: video}}}
`)
	if err := reloader.Reload(); err != nil {
		t.Fatalf("Reload() without a change: %v", err)
	}
	write(credentials, account("2"))
	if err := reloader.Reload(); err == nil || !strings.Contains(err.Error(), "credentials file") {
		t.Errorf("Reload() with other credentials: %v", err)
	}
}

func TestSetPrices(t *testing.T) {
	reloader, _, _ := testReloader(t, strings.Replace(testConfiguration, "  openai:\n", "  openai:\n    billing: {tier: flex}\n", 1))
	before := reloader.Holder.Current()
	if err := reloader.SetPrices(pricing.Default()); err == nil || reloader.Holder.Current() != before {
		t.Errorf("prices without the tier of the provider: %v", err)
	}
	prices := pricesFrom(t, "  openai/*: {pricing: {per_call: 1}, tiers: {flex: {multiplier: 0.5}}}\n")
	if err := reloader.SetPrices(prices); err != nil {
		t.Fatal(err)
	}
	if after := reloader.Holder.Current(); after.Pricing != pricing.Estimator(prices) || after.Registry != before.Registry {
		t.Errorf("snapshot = %+v", after)
	}
}

func TestSettingsThatNeedARestart(t *testing.T) {
	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	base := func() *config.Config {
		cfg := config.Default()
		cfg.Auth.Mode = config.AuthModeProject
		cfg.Auth.APIKeys.Peppers = map[string]string{"one": "pepper"}
		cfg.Security.TokenSigning.Keys = map[string]string{"one": "key"}
		cfg.Files.Lifecycle.Keys = map[string]string{"one": "key"}
		cfg.Files.Storage = config.FileStorageConfig{BlobStore: "s3", DeploymentID: "current", S3: config.FileS3Config{Bucket: "files", AccessKeyID: "a"}}
		cfg.Providers = map[string]config.ProviderConfig{"openai": {
			DeploymentID: "primary", APIKey: "credential", BaseURL: "https://api.openai.com/v1",
			CleanupAuthorities: []config.ProviderCleanupAuthorityConfig{{DeploymentID: "older", APIKey: "older"}},
			RuntimeAuthorities: []config.ProviderRuntimeAuthorityConfig{
				{DeploymentID: "old", RetainUntil: "2026-07-02T00:00:00Z", APIKey: "old"},
				{DeploymentID: "expired", RetainUntil: "2026-06-30T00:00:00Z", APIKey: "expired"},
			},
			Models: map[string]config.ModelConfig{"one": {Modality: modality.ModalityChat}},
		}}
		return &cfg
	}
	openai := func(change func(*config.ProviderConfig)) func(*config.Config) {
		return func(cfg *config.Config) {
			account := cfg.Providers["openai"]
			change(&account)
			cfg.Providers["openai"] = account
		}
	}
	for name, test := range map[string]struct {
		change  func(*config.Config)
		problem string // empty if a reload can do it
	}{
		"nothing":            {func(*config.Config) {}, ""},
		"profile":            {func(cfg *config.Config) { cfg.Deployment.Profile = config.DeploymentProduction }, "runtime.deployment"},
		"port":               {func(cfg *config.Config) { cfg.Server.Port++ }, "runtime.server"},
		"auth mode":          {func(cfg *config.Config) { cfg.Auth.Mode = config.AuthModeNone }, "runtime.auth.mode"},
		"pepper":             {func(cfg *config.Config) { cfg.Auth.APIKeys.Peppers["two"] = "pepper" }, "runtime.auth.api_keys"},
		"insecure transport": {func(cfg *config.Config) { cfg.Security.DangerouslyAllowInsecureDependencyTransport = true }, "dangerously_allow_insecure_dependency_transport"},
		"store":              {func(cfg *config.Config) { cfg.Store.DSN = "other" }, "runtime.store"},
		"cache driver":       {func(cfg *config.Config) { cfg.Cache.Driver = "other" }, "runtime.cache.driver, url and tls"},
		"cache address":      {func(cfg *config.Config) { cfg.Cache.URL = "rediss://other" }, "runtime.cache.driver, url and tls"},
		"cache certificate":  {func(cfg *config.Config) { cfg.Cache.TLS.CAFile = "other.pem" }, "runtime.cache.driver, url and tls"},
		"price file":         {func(cfg *config.Config) { cfg.Pricing.File = "other.yaml" }, "runtime.pricing.file"},
		"price interval":     {func(cfg *config.Config) { cfg.Pricing.ReloadIntervalSeconds++ }, "runtime.pricing.file"},
		"MCP keys":           {func(cfg *config.Config) { cfg.MCP.Auth = []string{"oauth"} }, "runtime.mcp.auth and oauth"},
		"MCP resource":       {func(cfg *config.Config) { cfg.MCP.OAuth.ResourceURI = "https://other" }, "runtime.mcp.auth and oauth"},
		"log format":         {func(cfg *config.Config) { cfg.Observability.Logging.Format = "text" }, "logging.format"},
		"metrics path":       {func(cfg *config.Config) { cfg.Observability.Metrics.Path = "/other" }, "metrics.path"},
		"metrics listener":   {func(cfg *config.Config) { cfg.Observability.Metrics.ListenAddress = "127.0.0.1:1" }, "metrics.listen_address"},
		"audit":              {func(cfg *config.Config) { cfg.Observability.Audit.Enabled = !cfg.Observability.Audit.Enabled }, "audit.enabled"},
		"traces":             {func(cfg *config.Config) { cfg.Observability.Traces.Enabled = !cfg.Observability.Traces.Enabled }, "observability.traces"},
		"signing key gone":   {func(cfg *config.Config) { cfg.Security.TokenSigning.Keys = map[string]string{"two": "key"} }, "runtime.security.token_signing must keep every key"},
		"signing key added": {func(cfg *config.Config) {
			cfg.Security.TokenSigning.Keys["two"] = "other"
			cfg.Security.TokenSigning.ActiveKeyID = "two"
		}, ""},
		"file key changed":   {func(cfg *config.Config) { cfg.Files.Lifecycle.Keys["one"] = "other" }, "runtime.files.lifecycle must keep every key"},
		"bucket":             {func(cfg *config.Config) { cfg.Files.Storage.S3.Bucket = "other" }, "file stores"},
		"bucket credentials": {func(cfg *config.Config) { cfg.Files.Storage.S3.AccessKeyID = "b" }, "file stores"},
		"retained store": {func(cfg *config.Config) {
			cfg.Files.Storage.RetainedAuthorities = []config.FileStorageAuthorityConfig{{BlobStore: "disk", DeploymentID: "old", DiskPath: "/srv/old"}}
		}, "file stores"},
		"file limits":      {func(cfg *config.Config) { cfg.Files.Storage.MaxProjectFiles++ }, ""},
		"provider removed": {func(cfg *config.Config) { delete(cfg.Providers, "openai") }, "provider openai cannot be removed"},
		"provider added":   {func(cfg *config.Config) { cfg.Providers["xai"] = config.ProviderConfig{APIKey: "x"} }, "provider xai cannot be added"},
		"credential":       {openai(func(account *config.ProviderConfig) { account.APIKey = "other" }), "connection of provider openai"},
		"credentials file": {openai(func(account *config.ProviderConfig) { account.CredentialsFile = "other.json" }), "connection of provider openai"},
		"files address":    {openai(func(account *config.ProviderConfig) { account.FilesBaseURL = "https://other" }), "connection of provider openai"},
		"rotation": {openai(func(account *config.ProviderConfig) {
			account.CleanupAuthorities = append(account.CleanupAuthorities, account.ProviderConnection)
			account.DeploymentID, account.APIKey = "next", "next"
		}), "connection of provider openai"},
		"cleanup authority":         {openai(func(account *config.ProviderConfig) { account.CleanupAuthorities = nil }), "cleanup authorities of provider openai"},
		"runtime authority removed": {openai(func(account *config.ProviderConfig) { account.RuntimeAuthorities = nil }), "runtime authorities of provider openai"},
		"expired authority removed": {openai(func(account *config.ProviderConfig) { account.RuntimeAuthorities = account.RuntimeAuthorities[:1] }), ""},
		"models": {openai(func(account *config.ProviderConfig) {
			account.Models = map[string]config.ModelConfig{"two": {Modality: modality.ModalityChat}}
		}), ""},
	} {
		t.Run(name, func(t *testing.T) {
			next := base()
			test.change(next)
			err := validateReloadable(base(), next, now)
			if test.problem == "" {
				if err != nil {
					t.Errorf("a reload is refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.problem) {
				t.Errorf("error = %v, want %q", err, test.problem)
			}
		})
	}
}

func TestLogLevel(t *testing.T) {
	for name, want := range map[string]slog.Level{
		"debug": slog.LevelDebug, "INFO": slog.LevelInfo, "warn": slog.LevelWarn, "Error": slog.LevelError, "": slog.LevelInfo,
	} {
		if got := LogLevel(name); got != want {
			t.Errorf("LogLevel(%q) = %s, want %s", name, got, want)
		}
	}
}
