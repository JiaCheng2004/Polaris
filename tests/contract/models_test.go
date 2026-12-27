package contract_test

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/catalog"
)

// Every name in a shipped file leads to a model of the catalog, and production accepts
// that model: it has the limits and the prices from which the gateway computes budgets.
func TestShippedConfigurationsNameUsableModels(t *testing.T) {
	root := repositoryRoot(t)
	t.Chdir(root) // The paths in the files are relative to the repository.
	models, err := catalog.Default()
	if err != nil {
		t.Fatal(err)
	}
	unread := map[string]bool{}
	for _, directory := range []string{"providers", "routing"} {
		for _, file := range shippedFiles(t, filepath.Join(root, "config", directory, "*.yaml")) {
			unread[file] = true
		}
	}

	for _, path := range append(shippedFiles(t, filepath.Join(root, "config", "polaris*.yaml")), edgeConfiguration(t, root)) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			files, err := config.ConfigFiles(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				delete(unread, file)
				setVariables(t, file)
			}
			cfg, _, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			for providerName, settings := range cfg.Providers {
				for model := range settings.Models {
					if _, known := models.Lookup(providerName + "/" + model); !known {
						t.Errorf("%s/%s is not in the catalog", providerName, model)
					}
				}
			}
			usable(t, cfg)
		})
	}
	for file := range unread {
		t.Errorf("no shipped configuration imports %s", file)
	}
}

func TestProvidersAreDocumented(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	page, err := os.ReadFile(filepath.Join(root, "docs", "PROVIDERS.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range shippedFiles(t, filepath.Join(root, "config", "providers", "*.yaml")) {
		if name := strings.TrimSuffix(filepath.Base(file), ".yaml"); !strings.Contains(string(page), "| `"+name+"` |") {
			t.Errorf("docs/PROVIDERS.md does not list %s", name)
		}
	}
}

// The same holds for the models of the catalog that no file names. Two providers still
// lack some prices and limits.
func TestCatalogModelsAreUsable(t *testing.T) {
	t.Parallel()
	models, err := catalog.Default()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{}
	for _, entry := range models.Entries() {
		if entry.Provider == "bytedance" || entry.Provider == "qwen" {
			continue
		}
		if cfg.Providers[entry.Provider].Models == nil {
			cfg.Providers[entry.Provider] = config.ProviderConfig{Models: map[string]config.ModelConfig{}}
		}
		cfg.Providers[entry.Provider].Models[entry.ModelID] = config.ModelConfig{
			Modality: entry.Modality, Capabilities: entry.Capabilities, MaxOutputTokens: entry.MaxOutputTokens,
		}
	}
	usable(t, &cfg)
}

func usable(t *testing.T, cfg *config.Config) {
	t.Helper()
	cfg.Deployment.Profile = config.DeploymentProduction
	registry, warnings, err := provider.Configured(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, warning := range warnings {
		t.Error(warning)
	}
	if err := gwruntime.ValidatePrices(cfg, registry, pricing.Default()); err != nil {
		t.Error(err)
	}
}

// edgeConfiguration arranges the configuration of the published image as the image does.
func edgeConfiguration(t *testing.T, root string) string {
	t.Helper()
	image := t.TempDir()
	for _, directory := range []string{"providers", "routing"} {
		if err := os.Mkdir(filepath.Join(image, directory), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, file := range shippedFiles(t, filepath.Join(root, "config", directory, "*.yaml")) {
			copyFile(t, file, filepath.Join(image, directory, filepath.Base(file)))
		}
	}
	path := filepath.Join(image, "polaris.edge.yaml")
	copyFile(t, filepath.Join(root, "deployments", "polaris.edge.yaml"), path)
	return path
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	if err := os.WriteFile(to, []byte(read(t, from)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// shippedFiles leaves out the files that belong to the operator of this checkout.
func shippedFiles(t *testing.T, pattern string) []string {
	t.Helper()
	files, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	files = slices.DeleteFunc(files, func(file string) bool { return strings.HasSuffix(file, ".local.yaml") })
	if len(files) == 0 {
		t.Fatalf("%s matches no file", pattern)
	}
	return files
}

// setVariables gives every variable that a file refers to a value that the loader accepts.
func setVariables(t *testing.T, file string) {
	t.Helper()
	values := map[string]string{
		"DATABASE_URL":              "postgres://polaris:polaris@db.example.com:5432/polaris?sslmode=verify-full",
		"VALKEY_URL":                "rediss://:polaris@cache.example.com:6379/0",
		"POLARIS_FILES_S3_ENDPOINT": "objects.example.com",
		"POLARIS_OTEL_ENDPOINT":     "https://collector.example.com",
	}
	for name := range references(t, file) {
		t.Setenv(name, cmp.Or(values[name], "0123456789abcdef0123456789abcdef"))
	}
}
