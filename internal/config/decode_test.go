package config

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLoadKeepsTextAsWritten(t *testing.T) {
	for _, written := range []string{
		"012345678901", "0777", "0x1F", "2026-07-18", "2026-07-18T10:00:00Z", "1e3", "1.10", "1_000",
		"18446744073709551616", "true", "Yes", ".inf", ".nan", "-0", "<<", "12:30:45", `"~"`, "'null'", "a b", "ünï",
	} {
		cfg, _, problems := loadText(t, "version: 3\nproviders: {openai: {credentials: {api_key: "+written+"}, models: {use: [gpt-6.2-sol]}}}\n")
		if problems != "" {
			t.Errorf("%s: %s", written, problems)
			continue
		}
		if got, want := cfg.Providers["openai"].APIKey, strings.Trim(written, `"'`); got != want {
			t.Errorf("api_key: %s was read as %q", written, got)
		}
	}
}

func TestLoadReadsScalars(t *testing.T) {
	type value struct {
		key     string
		written string
		want    any // nil if the value must be rejected
	}
	for _, test := range []value{
		{"server.port", "8080", 8080},
		{"server.port", "8080.0", 8080},
		{"server.port", "0x1F90", 8080},
		{"server.port", "0o17620", 8080},
		{"server.port", "8_080", 8080},
		{"server.port", "8080.5", nil},
		{"server.port", `"8080"`, nil},
		{"server.port", "true", nil},
		{"server.port", "2026-01-01", nil},
		{"server.port", "[8080]", nil},
		{"server.max_body_bytes", "1e8", int64(100_000_000)},
		{"server.max_body_bytes", "9223372036854775807", int64(9223372036854775807)},
		{"server.max_body_bytes", "9223372036854775808", nil},
		{"server.max_body_bytes", "1e300", nil},
		{"server.max_body_bytes", ".inf", nil},
		{"server.max_body_bytes", ".nan", nil},
		{"server.max_body_bytes", "-1", nil},
		{"server.read_timeout", "90s", 90 * time.Second},
		{"server.read_timeout", `"1.5h"`, 90 * time.Minute},
		{"server.read_timeout", "1h30m0.5s", 90*time.Minute + 500*time.Millisecond},
		{"server.read_timeout", "30", nil},
		{"server.read_timeout", "0", nil},
		{"server.read_timeout", `"30"`, nil},
		{"server.read_timeout", "1:30", nil},
		{"server.read_timeout", "5 m", nil},
		{"server.idle_timeout", `"0"`, time.Duration(0)},
		{"server.idle_timeout", "-5s", nil},
		{"observability.traces.sample_ratio", "0.25", 0.25},
		{"observability.traces.sample_ratio", "1", 1.0},
		{"observability.traces.sample_ratio", "1e-3", 0.001},
		{"observability.traces.sample_ratio", ".nan", nil},
		{"observability.traces.sample_ratio", ".inf", nil},
		{"observability.traces.sample_ratio", "-.inf", nil},
		{"observability.traces.sample_ratio", "1e999", nil},
		{"observability.traces.sample_ratio", `"0.5"`, nil},
		{"reliability.retry_budget_ratio", ".nan", nil},
		{"cache.response_cache.similarity_threshold", ".NaN", nil},
		{"mcp.enabled", "true", true},
		{"mcp.enabled", "TRUE", true},
		{"mcp.enabled", "yes", true},
		{"mcp.enabled", `"true"`, true},
		{"mcp.enabled", "off", false},
		{"mcp.enabled", "1", nil},
		{"mcp.enabled", "maybe", nil},
	} {
		cfg, _, problems := loadText(t, "version: 3\nruntime:\n  "+nest(test.key, test.written)+"\n")
		if test.want == nil {
			if !strings.Contains(problems, "runtime."+test.key) {
				t.Errorf("%s: %s: problems = %q", test.key, test.written, problems)
			}
			continue
		}
		if problems != "" {
			t.Errorf("%s: %s: %s", test.key, test.written, problems)
			continue
		}
		if got := settingAt(cfg, "runtime."+test.key).Interface(); got != test.want {
			t.Errorf("%s: %s = %v, want %v", test.key, test.written, got, test.want)
		}
	}
}

// nest writes a.b.c and a value as {a: {b: {c: value}}} without the outer braces.
func nest(path, value string) string {
	keys := strings.Split(path, ".")
	return strings.Join(keys, ": {") + ": " + value + strings.Repeat("}", len(keys)-1)
}

func TestLoadReplacesListsAndExtendsMaps(t *testing.T) {
	cfg, _, problems := loadText(t, `version: 3
runtime:
  server: {cors: {allowed_methods: [GET], exposed_headers: []}}
  files: {lifecycle: {keys: {"2026-07": 0123456789012345678901234567890123}}}
`)
	if problems != "" {
		t.Fatal(problems)
	}
	if got := cfg.Server.CORS; !reflect.DeepEqual(got.AllowedMethods, []string{"GET"}) || len(got.ExposedHeaders) != 0 || len(got.AllowedOrigins) != 8 {
		t.Errorf("cors = %+v", got)
	}
	if keys := cfg.Files.Lifecycle.Keys; len(keys) != 2 || keys["2026-07"] == "" || keys[DefaultEvaluationFileLifecycleKeyID] == "" {
		t.Errorf("lifecycle keys = %v", keys)
	}
}

func TestLoadSuggestsTheClosestKey(t *testing.T) {
	for written, want := range map[string]string{
		"runtime: {serverr: {}}":                       "runtime.serverr is not a known setting; did you mean server?",
		"runtim: {}":                                   "runtim is not a known setting; did you mean runtime?",
		"xyz: {}":                                      "xyz is not a known setting",
		"runtime: {server: {prot: 1}}":                 "runtime.server.prot is not a known setting; did you mean port?",
		"runtime: {store: {max_conections: 1}}":        "runtime.store.max_conections is not a known setting; did you mean max_connections?",
		"routing: {fallbacks: [{form: a/b, to: []}]}":  "routing.fallbacks[0].form is not a known setting; did you mean from?",
		"runtime: {auth: {api_keys: {pepers: {}}}}":    "runtime.auth.api_keys.pepers is not a known setting; did you mean peppers?",
		"runtime: {server: {CORS: {}}}":                "runtime.server.CORS is not a known setting",
		"runtime: {control_plane: {admision: {}}}":     "runtime.control_plane.admision is not a known setting; did you mean admission?",
		"runtime: {cache: {rate_limit: {window: 1m}}}": "runtime.cache.rate_limit.window is no longer a setting: the window of a limit always slides",
	} {
		_, _, problems := loadText(t, "version: 3\n"+written+"\n")
		if first, _, _ := strings.Cut(problems, "\n"); first != "polaris.yaml:2: "+want && !strings.Contains(problems, want) {
			t.Errorf("%s: %s, want %s", written, problems, want)
		}
	}
}

func TestEditDistance(t *testing.T) {
	for _, test := range []struct {
		a, b string
		want int
	}{{"", "", 0}, {"", "abc", 3}, {"abc", "", 3}, {"abc", "abc", 0}, {"prot", "port", 2}, {"abc", "bc", 1}, {"kitten", "sitting", 3}} {
		if got := editDistance(test.a, test.b); got != test.want {
			t.Errorf("%q and %q: %d, want %d", test.a, test.b, got, test.want)
		}
	}
}

func TestLenientLoadOnlyWarnsAboutUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/polaris.yaml"
	load := func(content string) (*Config, []string, error) {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadWithOptions(path, LoadOptions{Lenient: true})
	}
	cfg, warnings, err := load("version: 3\nfuture: {a: 1}\nruntime: {auth: {admin_key_hash: old}, server: {port: 81, shiny: true}}\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		path + ":2: future is not a known setting and is ignored",
		path + ":3: runtime.auth.admin_key_hash has no effect and can be removed: use bootstrap_admin_key_hash",
		path + ":3: runtime.server.shiny is not a known setting and is ignored",
	}
	if cfg.Server.Port != 81 || !reflect.DeepEqual(warnings, want) {
		t.Errorf("port = %d, warnings = %q", cfg.Server.Port, warnings)
	}
	for _, content := range []string{
		"version: 3\nruntime:\n",
		"version: 3\nruntime: {server: {port: x}}\n",
		"version: 3\nruntime: {server: {port: 99999}}\n",
		"version: 3\nfuture: {}\nfuture: {}\n",
	} {
		if _, _, err := load(content); err == nil {
			t.Errorf("lenient mode accepted %q", content)
		}
	}
}

func TestLoadHandlesRetiredSettings(t *testing.T) {
	for _, test := range []struct{ path, harmless, used, advice string }{
		{"runtime.auth.admin_key_hash", `""`, "sha256:00", "use bootstrap_admin_key_hash"},
		{"runtime.tools.local", "{}", "{echo: {implementation: echo}}", "the built-in tools are always available"},
		{"runtime.cache.response_cache.semantic.embedder", "registry", "none", "embedding_model selects the model"},
		{"runtime.files.understanding", "{}", "{enabled: true}", "models that can read a file get the file itself"},
		{"runtime.cache.rate_limit.window", `""`, "sliding", "the window of a limit always slides"},
	} {
		_, warnings, problems := loadText(t, "version: 3\n"+nest(test.path, test.harmless)+"\n")
		if want := "polaris.yaml:2: " + test.path + " has no effect and can be removed: " + test.advice; warnings != want || problems != "" {
			t.Errorf("warnings = %s, problems = %s, want %s", warnings, problems, want)
		}
		_, _, problems = loadText(t, "version: 3\n"+nest(test.path, test.used)+"\n")
		if want := "polaris.yaml:2: " + test.path + " is no longer a setting: " + test.advice; problems != want {
			t.Errorf("problems = %s, want %s", problems, want)
		}
	}
	const policy = "version: 3\nruntime: {guardrails: {policies: [{name: a, phase: both, action: block, fail_mode: closed, match: {model: \"*\", modality: %s}, detectors: {pii: {}}}]}}\n"
	if _, warnings, problems := loadText(t, fmt.Sprintf(policy, "chat")); problems != "" || !strings.Contains(warnings, "policies[0].match.modality has no effect") {
		t.Errorf("warnings = %s, problems = %s", warnings, problems)
	}
	if _, _, problems := loadText(t, fmt.Sprintf(policy, "image")); !strings.Contains(problems, "policies[0].match.modality is no longer a setting: guardrails apply to chat only") {
		t.Errorf("problems = %s", problems)
	}
	_, _, problems := loadText(t, `version: 3
providers: {openai: {transport: {retry: {backoff: exponential}}}}
routing: {fallbacks: [{from: a/b, to: [c/d], on: [timeout]}]}
`)
	for _, want := range []string{
		"providers.openai.transport.retry.backoff is no longer a setting: the pauses always grow exponentially",
		"routing.fallbacks[0].on is no longer a setting: a fallback follows every failure that another model may not have",
	} {
		if !strings.Contains(problems, want) {
			t.Errorf("problems = %s, want %s", problems, want)
		}
	}
}

func TestParseRateLimit(t *testing.T) {
	for _, want := range []struct {
		raw    string
		limit  int64
		window time.Duration
	}{
		{"60/min", 60, time.Minute}, {"1/s", 1, time.Second}, {"2/sec", 2, time.Second}, {"3/second", 3, time.Second},
		{"4/m", 4, time.Minute}, {"5/minute", 5, time.Minute}, {"6/h", 6, time.Hour}, {"7/hour", 7, time.Hour},
		{"8/d", 8, 24 * time.Hour}, {"9/DAY", 9, 24 * time.Hour}, {" 10/min ", 10, time.Minute},
		{"9223372036854775807/min", 9223372036854775807, time.Minute},
	} {
		if limit, window, err := ParseRateLimit(want.raw); err != nil || limit != want.limit || window != want.window {
			t.Errorf("ParseRateLimit(%q) = %d, %s, %v", want.raw, limit, window, err)
		}
	}
	for _, raw := range []string{
		"", " ", "/", "60", "60/", "/min", "0/min", "-1/min", "1.5/min", "x/min", "60/year", "60/min/s", "60 /min", "60/ min", "9223372036854775808/min", "unlimited",
	} {
		if limit, window, err := ParseRateLimit(raw); err == nil || limit != 0 || window != 0 {
			t.Errorf("ParseRateLimit(%q) = %d, %s, %v", raw, limit, window, err)
		}
	}
}
