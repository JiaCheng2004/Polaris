package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestEveryEnvironmentOverrideReplacesItsSetting(t *testing.T) {
	type sample struct {
		text string
		want any
	}
	samples := map[reflect.Type]sample{
		reflect.TypeFor[string]():            {"override", "override"},
		reflect.TypeFor[AuthMode]():          {"external", AuthModeExternal},
		reflect.TypeFor[DeploymentProfile](): {"production", DeploymentProduction},
		reflect.TypeFor[int]():               {"4321", 4321},
		reflect.TypeFor[int64]():             {"4321", int64(4321)},
		reflect.TypeFor[float64]():           {"0.125", 0.125},
		reflect.TypeFor[time.Duration]():     {"43s", 43 * time.Second},
	}
	for name, path := range environmentOverrides {
		cfg := Default()
		field := settingAt(&cfg, path)
		test, ok := samples[field.Type()]
		if field.Kind() == reflect.Bool {
			test = sample{strconv.FormatBool(!field.Bool()), !field.Bool()}
		} else if !ok {
			t.Fatalf("%s: no sample for %s", name, field.Type())
		}
		t.Setenv(name, test.text)
		report := newReport()
		applyEnvironment(&cfg, report)
		if got := settingAt(&cfg, path).Interface(); got != test.want || report.err() != nil {
			t.Errorf("%s set %s to %v, want %v; %v", name, path, got, test.want, report.err())
		}
		if at := report.locate(path); at != (position{file: name}) {
			t.Errorf("%s: position = %v", name, at)
		}

		t.Setenv(name, "")
		cfg = Default()
		applyEnvironment(&cfg, newReport())
		if !reflect.DeepEqual(cfg, Default()) {
			t.Errorf("an empty %s changed the configuration", name)
		}
	}
}

func TestEnvironmentWinsOverFiles(t *testing.T) {
	t.Setenv("POLARIS_PORT", "9001")
	t.Setenv("POLARIS_CACHE_DRIVER", "valkey")
	cfg, _, problems := loadText(t, "version: 3\nruntime: {server: {port: 81}, cache: {url: redis://localhost}}\n")
	if problems != "" || cfg.Server.Port != 9001 || cfg.Cache.Driver != "valkey" {
		t.Errorf("port = %d, driver = %s, problems = %s", cfg.Server.Port, cfg.Cache.Driver, problems)
	}
}

func TestCommandLineWinsOverFilesAndEnvironment(t *testing.T) {
	t.Setenv("POLARIS_PORT", "9001")
	t.Setenv("POLARIS_LOG_LEVEL", "debug")
	path := filepath.Join(t.TempDir(), "polaris.yaml")
	if err := os.WriteFile(path, []byte("version: 3\nruntime: {server: {port: 81}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := LoadWithOptions(path, LoadOptions{Port: 9100, LogLevel: "warn"})
	if err != nil || cfg.Server.Port != 9100 || cfg.Observability.Logging.Level != "warn" {
		t.Errorf("port = %d, level = %s, error = %v", cfg.Server.Port, cfg.Observability.Logging.Level, err)
	}
	_, _, err = LoadWithOptions(path, LoadOptions{Port: 70000, LogLevel: "loud"})
	if err == nil || !strings.Contains(err.Error(), "runtime.server.port must be between 1 and 65535, got 70000") ||
		!strings.Contains(err.Error(), `runtime.observability.logging.level "loud" is invalid`) {
		t.Errorf("unusable values give %v", err)
	}
}

func TestEnvironmentRejectsUnusableValues(t *testing.T) {
	for name, value := range map[string]string{
		"POLARIS_PORT": "80a", "POLARIS_MAX_BODY_BYTES": "0x10", "POLARIS_FILES_ENABLED": "maybe",
		"POLARIS_OTEL_SAMPLE_RATIO": "NaN", "POLARIS_EXTERNAL_AUTH_MAX_CLOCK_SKEW": "30", "POLARIS_AUTH_MODE": "open",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			_, _, problems := loadText(t, "version: 3\n")
			if want := name + ": " + environmentOverrides[name] + " "; len(problems) < len(want) || problems[:len(want)] != want {
				t.Errorf("problems = %s, want %s…", problems, want)
			}
		})
	}
}

func TestSecretsFromTheEnvironmentBecomeTheActiveKey(t *testing.T) {
	secret := strings.Repeat("s", 32)
	t.Setenv("POLARIS_API_KEY_PEPPER", secret)
	t.Setenv("POLARIS_TOKEN_SIGNING_KEY", secret)

	cfg, _, problems := loadText(t, "version: 3\n")
	if problems != "" {
		t.Fatal(problems)
	}
	if keys := cfg.Auth.APIKeys; keys.ActivePepperID != "primary" || keys.Peppers["primary"] != secret {
		t.Errorf("api_keys = %v", keys)
	}
	if keys := cfg.Security.TokenSigning; keys.ActiveKeyID != "primary" || keys.Keys["primary"] != secret {
		t.Errorf("token_signing = %v", keys)
	}

	t.Setenv("POLARIS_TOKEN_SIGNING_ACTIVE_KEY_ID", "new")
	cfg, _, problems = loadText(t, `version: 3
runtime:
  auth: {api_keys: {active_pepper_id: b, peppers: {a: old-a, b: old-b}}}
  security: {token_signing: {active_key_id: old, keys: {old: ssssssssssssssssssssssssssssssss-old}}}
`)
	if problems != "" {
		t.Fatal(problems)
	}
	if peppers := cfg.Auth.APIKeys.Peppers; peppers["a"] != "old-a" || peppers["b"] != secret {
		t.Errorf("peppers = %v", peppers)
	}
	if keys := cfg.Security.TokenSigning; keys.ActiveKeyID != "new" || keys.Keys["new"] != secret || len(keys.Keys) != 2 {
		t.Errorf("token_signing = %v", keys)
	}
}
