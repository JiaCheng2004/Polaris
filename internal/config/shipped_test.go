package config

import (
	"cmp"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var referencePattern = regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)\}`)

// setReferences gives every environment variable that the files refer to a value
// that validation accepts.
func setReferences(t *testing.T, paths ...string) {
	t.Helper()
	values := map[string]string{
		"DATABASE_URL":                "postgres://polaris:polaris@db.example.com:5432/polaris?sslmode=verify-full",
		"VALKEY_URL":                  "rediss://:polaris@cache.example.com:6379/0",
		"POLARIS_FILES_S3_ENDPOINT":   "objects.example.com",
		"POLARIS_OTEL_ENDPOINT":       "https://collector.example.com",
		"OPENAI_RETIRED_RETAIN_UNTIL": time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339),

		"POLARIS_BOOTSTRAP_ADMIN_KEY_HASH": "sha256:" + strings.Repeat("0123456789abcdef", 4),
	}
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, reference := range referencePattern.FindAllStringSubmatch(string(content), -1) {
			t.Setenv(reference[1], cmp.Or(values[reference[1]], "0123456789abcdef0123456789abcdef"))
		}
	}
}

// With one provider, the log of a new installation must not begin with a list of all others.
func TestShippedConfigurationWithOneProvider(t *testing.T) {
	t.Chdir("../..")
	setReferences(t, "config/polaris.example.yaml")
	t.Setenv("OPENAI_API_KEY", "key")
	if _, warnings, err := Load("config/polaris.example.yaml"); err != nil || len(warnings) > 0 {
		t.Errorf("warnings:\n%s\nerror: %v", strings.Join(warnings, "\n"), err)
	}
}

// TestShippedConfigurationsLoad loads every configuration that the gateway can
// be started with. All providers get credentials: production checks the models
// of a provider only if it has some, so a mistake would show up late.
func TestShippedConfigurationsLoad(t *testing.T) {
	t.Chdir("../..") // The paths in the files are relative to the repository.
	paths, err := filepath.Glob("config/polaris*.yaml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("found no configuration: %v", err)
	}
	for _, path := range paths {
		if strings.HasSuffix(path, ".local.yaml") {
			continue // private to a developer
		}
		t.Run(filepath.Base(path), func(t *testing.T) {
			files, err := ConfigFiles(path)
			if err != nil {
				t.Fatal(err)
			}
			setReferences(t, files...)
			cfg, warnings, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(warnings) > 0 {
				t.Errorf("warnings:\n%s", strings.Join(warnings, "\n"))
			}
			for name, provider := range cfg.Providers {
				if !provider.RuntimeEnabled(name) {
					t.Errorf("provider %s has no credentials", name)
				}
			}
		})
	}
}
