package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/pricing"
)

const configurationPage = "docs/CONFIGURATION.md"

func readConfigurationPage(t *testing.T) string {
	t.Helper()
	t.Chdir("../..") // The paths in the examples are relative to the repository.
	page, err := os.ReadFile(configurationPage)
	if err != nil {
		t.Fatal(err)
	}
	return string(page)
}

// TestDocumentedExamplesLoad loads every YAML example of the documentation. An example
// with a version claims to be complete, so it is loaded as it is: a configuration, or a
// file with prices. The others show some settings, which are laid over the production
// configuration if they belong to it, and otherwise over one with all providers.
func TestDocumentedExamplesLoad(t *testing.T) {
	examples := documentedExamples(t)

	// The paths in the examples are relative to the directory in which Polaris runs.
	root := t.TempDir()
	write := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"providers", "routing", "provider-manifests"} {
		if err := os.CopyFS(filepath.Join(root, "config", name), os.DirFS(filepath.Join("../../config", name))); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"polaris.example.yaml", "polaris.live-smoke.yaml"} {
		content, err := os.ReadFile(filepath.Join("../../config", name))
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(root, "config", name), string(content))
	}
	write(t, filepath.Join(root, "pricing.yaml"), "version: 1\nmodels: {}\n")
	t.Chdir(root)

	configurations, prices := 0, 0
	for _, example := range examples {
		content := example.content
		switch first := regexp.MustCompile(`(?m)^\w+:.*$`).FindString(content); {
		case first == "version: 1":
			prices++
			t.Run(example.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "prices.yaml")
				write(t, path, content)
				if _, err := pricing.Load(path); err != nil {
					t.Fatal(err)
				}
			})
			continue
		case first == "version: 3":
		case !slices.Contains([]string{"runtime:", "providers:", "routing:"}, first):
			t.Errorf("%s: the example is no configuration and no price file, but %q", example.name, first)
			continue
		case strings.Contains(content, "profile: production"):
			content = "version: 3\nimports: [polaris.example.yaml]\n" + content
		default:
			content = "version: 3\nimports: [polaris.live-smoke.yaml]\n" + content
		}
		configurations++
		t.Run(example.name, func(t *testing.T) {
			path := filepath.Join("config", "example.yaml")
			write(t, path, content)
			files, err := ConfigFiles(path)
			if err != nil {
				t.Fatal(err)
			}
			setReferences(t, files...)
			_, warnings, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(warnings) > 0 {
				t.Errorf("warnings:\n%s", strings.Join(warnings, "\n"))
			}
		})
	}
	if configurations < 20 || prices == 0 {
		t.Errorf("found %d configurations and %d price files, so the examples are not recognized", configurations, prices)
	}
}

type documentedExample struct{ name, content string }

func documentedExamples(t *testing.T) []documentedExample {
	t.Helper()
	var examples []documentedExample
	for _, pattern := range []string{"*.md", "docs/*.md", "examples/*.md", "web/console/*.md"} {
		pages, err := filepath.Glob(filepath.Join("../..", pattern))
		if err != nil || len(pages) == 0 {
			t.Fatalf("%s matches no page (%v)", pattern, err)
		}
		for _, page := range pages {
			content, err := os.ReadFile(page)
			if err != nil {
				t.Fatal(err)
			}
			text := string(content)
			for _, match := range regexp.MustCompile("(?ms)^```ya?ml\n(.*?)^```$").FindAllStringSubmatchIndex(text, -1) {
				examples = append(examples, documentedExample{
					name:    fmt.Sprintf("%s line %d", filepath.Base(page), 2+strings.Count(text[:match[0]], "\n")),
					content: text[match[2]:match[3]],
				})
			}
		}
	}
	return examples
}

// TestDocumentedSettingsExist checks the settings that the page names in its
// text with their full path.
func TestDocumentedSettingsExist(t *testing.T) {
	schema := readSchema(t)
	page := readConfigurationPage(t)
	comparison := schemaComparison{t: t, definitions: schema["$defs"].(schemaNode)}
	names := regexp.MustCompile("`((?:runtime|providers|routing)\\.[a-z_.\\[\\]]+)`").FindAllStringSubmatch(page, -1)
	if len(names) < 50 {
		t.Errorf("found only %d settings", len(names))
	}
	for _, name := range names {
		setting := schema
		for key := range strings.SplitSeq(strings.ReplaceAll(name[1], "[]", ".[]"), ".") {
			setting = comparison.resolve(setting)
			if key == "[]" {
				setting, _ = setting["items"].(schemaNode)
				continue
			}
			properties, _ := setting["properties"].(schemaNode)
			setting, _ = properties[key].(schemaNode)
		}
		if setting == nil {
			t.Errorf("%s names %s, which is not a setting", configurationPage, name[1])
		}
	}
}

func TestDocumentedVariablesMatchTheLoader(t *testing.T) {
	page := readConfigurationPage(t)
	documented := map[string]string{}
	for _, row := range regexp.MustCompile("(?m)^\\| `(POLARIS_[A-Z_]+)` \\| (.*) \\|$").FindAllStringSubmatch(page, -1) {
		documented[row[1]] = strings.ReplaceAll(row[2], "`", "")
	}
	want := maps.Clone(environmentOverrides)
	want["POLARIS_API_KEY_PEPPER"] = "the active entry of runtime.auth.api_keys.peppers"
	want["POLARIS_TOKEN_SIGNING_KEY"] = "the active entry of runtime.security.token_signing.keys"
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if documented[name] != want[name] {
			t.Errorf("%s: the page says %q, want %q", name, documented[name], want[name])
		}
		delete(documented, name)
	}
	for name := range documented {
		t.Errorf("%s is documented but not read", name)
	}
}
