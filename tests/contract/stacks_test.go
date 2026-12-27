package contract_test

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A variable that the production configuration or a provider file uses has to reach the
// gateway in every stack, and .env.example has to name it.
func TestStacksPassOnTheVariablesOfTheConfiguration(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	providers := references(t, filepath.Join(root, "config", "providers", "*.yaml"))
	all := maps.Clone(providers)
	maps.Copy(all, references(t, filepath.Join(root, "config", "polaris.example.yaml")))

	for file, required := range map[string]map[string]bool{
		"docker-compose.yml":       all,
		"docker-compose.dev.yml":   all,
		"docker-compose.local.yml": providers,
	} {
		passed := gatewayVariables(t, root, filepath.Join(root, "deployments", file))
		for name := range required {
			if !passed[name] {
				t.Errorf("deployments/%s does not pass %s to the gateway", file, name)
			}
		}
	}

	declared := map[string]bool{}
	for _, match := range regexp.MustCompile(`(?m)^(?:# )?([A-Z][A-Z0-9_]*)=`).FindAllStringSubmatch(read(t, filepath.Join(root, ".env.example")), -1) {
		declared[match[1]] = true
	}
	for name := range all {
		if !declared[name] {
			t.Errorf(".env.example does not name %s", name)
		}
	}
}

// references returns the variables that the files use as ${NAME}.
func references(t *testing.T, pattern string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		t.Fatalf("%s matches no file (%v)", pattern, err)
	}
	names := map[string]bool{}
	for _, file := range files {
		for _, match := range regexp.MustCompile(`\$\{([A-Z][A-Z0-9_]*)\}`).FindAllStringSubmatch(read(t, file), -1) {
			names[match[1]] = true
		}
	}
	return names
}

// gatewayVariables returns the variables that a stack gives to the service "polaris".
func gatewayVariables(t *testing.T, root, file string) map[string]bool {
	t.Helper()
	var stack struct {
		Services struct {
			Polaris struct {
				EnvFile     string         `yaml:"env_file"`
				Environment map[string]any `yaml:"environment"`
			} `yaml:"polaris"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(read(t, file)), &stack); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	names := map[string]bool{}
	for name := range stack.Services.Polaris.Environment {
		names[name] = true
	}
	for line := range strings.Lines(read(t, filepath.Join(root, stack.Services.Polaris.EnvFile))) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			names[line] = true
		}
	}
	return names
}

func read(t *testing.T, file string) string {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
