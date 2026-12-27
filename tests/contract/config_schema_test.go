package contract_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// The tests of internal/config compare the schema with the settings that the
// loader knows. The tests here use the schema as an editor would.

func TestConfigurationJSONSchemaAcceptsEveryShippedYAML(t *testing.T) {
	root := repositoryRoot(t)
	schema := compileConfigSchema(t, root)

	paths := []string{filepath.Join(root, "deployments", "polaris.edge.yaml")}
	err := filepath.WalkDir(filepath.Join(root, "config"), func(path string, entry os.DirEntry, err error) error {
		// Files that end in .local.yaml belong to the operator of this checkout.
		if err == nil && !entry.IsDir() && filepath.Ext(path) == ".yaml" && !strings.HasSuffix(path, ".local.yaml") {
			paths = append(paths, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		instance, err := decodeYAMLAsJSONValue(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(instance); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestConfigurationJSONSchemaRejectsUnknownNestedFields(t *testing.T) {
	assertConfigurations(t, false,
		`{"version":3,"runtime":{"observability":{"metrics":{"typo":true}}}}`,
		`{"version":3,"runtime":{"reliability":{"breaker_defaults":{"typo":1}}}}`,
		`{"version":3,"runtime":{"cache":{"rate_limit":{"window":"sliding"}}}}`,
		`{"version":3,"providers":{"openai":{"models":{"overrides":{"custom":{"modality":"chat","typo":true}}}}}}`,
		`{"version":3,"providers":{"openai":{"transport":{"retry":{"backoff":"exponential"}},"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"billing":{"rate_tier":"priority"},"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"cleanup_authorities":[{"deployment_id":"retired","credentials":{"api_key":"old"},"models":{"use":["gpt-6.2-sol"]}}],"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"runtime_authorities":[{"deployment_id":"retired","retain_until":"2026-07-12T00:00:00Z","credentials":{"api_key":"old"},"models":{"use":["gpt-realtime-2.1"]},"typo":true}],"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"routing":{"selectors":{"chat":{"modality":"chat","typo":true}}}}`,
		`{"version":3,"routing":{"fallbacks":[{"from":"openai/gpt-6.2-sol","to":["anthropic/claude"],"on":["timeout"]}]}}`,
		`{"version":3,"runtime":{"tools":{"local":{}}}}`,
		`{"version":3,"runtime":{"files":{"storage":{"retained_authorities":[{"blob_store":"s3","deployment_id":"retired","typo":true}]}}}}`,
	)
}

func TestConfigurationJSONSchemaRejectsValuesTheLoaderRejects(t *testing.T) {
	assertConfigurations(t, false,
		`{"runtime":{}}`,
		`{"version":4}`,
		`{"version":3,"runtime":{"auth":null}}`,
		`{"version":3,"runtime":{"auth":[]}}`,
		`{"version":3,"runtime":{"server":{"read_timeout":30}}}`,
		`{"version":3,"runtime":{"server":{"read_timeout":0}}}`,
		`{"version":3,"runtime":{"server":{"read_timeout":"30"}}}`,
		`{"version":3,"runtime":{"cache":{"rate_limit":{"default":"60"}}}}`,
		`{"version":3,"runtime":{"cache":{"rate_limit":{"default":"0/min"}}}}`,
		`{"version":3,"runtime":{"auth":{"static_keys":[{"name":"a","key_hash":"secret","allowed_models":["*"]}]}}}`,
		`{"version":3,"routing":{"policies":[{"match":{"model":"openai/gpt-?"}}]}}`,
		`{"version":3,"routing":{"policies":[{"match":{"model":"openai/[a-z]*"}}]}}`,
	)
	assertConfigurations(t, true,
		`{"version":3}`,
		`{"version":3,"runtime":{"server":{"read_timeout":"1.5h","write_timeout":"0","idle_timeout":"${IDLE_TIMEOUT}"}}}`,
		`{"version":3,"runtime":{"cache":{"rate_limit":{"default":"60/min"}}}}`,
		`{"version":3,"routing":{"policies":[{"match":{"model":"accounts/fireworks/*"}}]}}`,
	)
}

func TestConfigurationJSONSchemaEnforcesProviderBillingShape(t *testing.T) {
	assertConfigurations(t, false,
		`{"version":3,"providers":{"openai":{"billing":{},"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"billing":{"tier":"gold"},"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"billing":{"deployment":" us"},"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"billing":{"deployment":1},"models":{"use":["gpt-6.2-sol"]}}}}`,
	)
	assertConfigurations(t, true,
		`{"version":3,"providers":{"anthropic":{"deployment_id":"credential-revision","billing":{"tier":"batch","deployment":"us"},"models":{"use":["claude-sonnet-4-6"]}}}}`,
	)
}

func TestConfigurationJSONSchemaEnforcesProductionFilesAuthorityTLS(t *testing.T) {
	const format = `{"version":3,"runtime":{"deployment":{"profile":"production"},"files":{"enabled":false}},"providers":{"qwen":{"transport":{"files_base_url":%q},"models":{"overrides":{"qwen-long":{"modality":"chat","capabilities":["file_reference"]}}}}}}`
	assertConfigurations(t, true, fmt.Sprintf(format, "https://dashscope.aliyuncs.com/compatible-mode/v1"))
	assertConfigurations(t, false, fmt.Sprintf(format, "http://dashscope.aliyuncs.com/compatible-mode/v1"))
}

func TestConfigurationJSONSchemaEnforcesCleanupAuthorityShape(t *testing.T) {
	assertConfigurations(t, false,
		`{"version":3,"providers":{"openai":{"cleanup_authorities":[],"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"cleanup_authorities":[{"credentials":{"api_key":"old"}}],"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"cleanup_authorities":[{"deployment_id":"retired"}],"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"cleanup_authorities":[{"deployment_id":"Retired","credentials":{"api_key":"old"}}],"models":{"use":["gpt-6.2-sol"]}}}}`,
	)
	assertConfigurations(t, true,
		`{"version":3,"providers":{"openai":{"deployment_id":"active","credentials":{"api_key":"current"},"cleanup_authorities":[{"deployment_id":"retired","credentials":{"api_key":"old"},"transport":{"base_url":"https://api.openai.com/v1"}}],"models":{"use":["gpt-6.2-sol"]}}}}`,
	)
}

func TestConfigurationJSONSchemaEnforcesRuntimeAuthorityShape(t *testing.T) {
	assertConfigurations(t, false,
		`{"version":3,"providers":{"openai":{"runtime_authorities":[],"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"runtime_authorities":[{"retain_until":"2026-07-12T00:00:00Z","credentials":{"api_key":"old"},"models":{"use":["gpt-realtime-2.1"]}}],"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"runtime_authorities":[{"deployment_id":"retired","credentials":{"api_key":"old"},"models":{"use":["gpt-realtime-2.1"]}}],"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"runtime_authorities":[{"deployment_id":"retired","retain_until":"2026-07-12T00:00:00-07:00","credentials":{"api_key":"old"},"models":{"use":["gpt-realtime-2.1"]}}],"models":{"use":["gpt-6.2-sol"]}}}}`,
		`{"version":3,"providers":{"openai":{"runtime_authorities":[{"deployment_id":"retired","retain_until":"2026-07-12T00:00:00Z","credentials":{"api_key":"old"}}],"models":{"use":["gpt-6.2-sol"]}}}}`,
	)
	assertConfigurations(t, true,
		`{"version":3,"providers":{"openai":{"deployment_id":"active","credentials":{"api_key":"current"},"runtime_authorities":[{"deployment_id":"retired","retain_until":"2099-07-12T00:00:00Z","credentials":{"api_key":"old"},"transport":{"base_url":"https://api.openai.com/v1"},"models":{"use":["gpt-realtime-2.1"]}}],"models":{"use":["gpt-6.2-sol"]}}}}`,
	)
}

func TestConfigurationJSONSchemaEnforcesRetainedFileStorageAuthorityShape(t *testing.T) {
	assertConfigurations(t, false,
		`{"version":3,"runtime":{"files":{"storage":{"retained_authorities":[{"blob_store":"disk","deployment_id":"retired"}]}}}}`,
		`{"version":3,"runtime":{"files":{"storage":{"retained_authorities":[{"blob_store":"s3","deployment_id":"retired","s3":{"bucket":"files"}}]}}}}`,
		`{"version":3,"runtime":{"files":{"storage":{"retained_authorities":[{"blob_store":"s3","deployment_id":"retired","s3":{"endpoint":"","bucket":"files"}}]}}}}`,
		`{"version":3,"runtime":{"files":{"storage":{"retained_authorities":[{"blob_store":"none","deployment_id":"retired"}]}}}}`,
	)
	assertConfigurations(t, true,
		`{"version":3,"runtime":{"files":{"storage":{"retained_authorities":[{"blob_store":"s3","deployment_id":"retired","s3":{"endpoint":"https://s3.example.com","bucket":"files"}}]}}}}`,
		`{"version":3,"runtime":{"files":{"storage":{"retained_authorities":[{"blob_store":"disk","deployment_id":"retired","disk_path":"/srv/files"}]}}}}`,
	)
}

func TestConfigurationJSONSchemaContainsNoOpenObjectEscapeHatches(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), "schema", "polaris.config.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	var inspect func(path string, value any)
	inspect = func(path string, value any) {
		switch typed := value.(type) {
		case map[string]any:
			if typed["type"] == "object" {
				additional, exists := typed["additionalProperties"]
				if !exists {
					t.Errorf("object schema %s does not declare additionalProperties", path)
				} else if open, ok := additional.(bool); ok && open {
					t.Errorf("object schema %s has additionalProperties=true", path)
				}
			}
			for key, child := range typed {
				inspect(path+"/"+key, child)
			}
		case []any:
			for index, child := range typed {
				inspect(fmt.Sprintf("%s/%d", path, index), child)
			}
		}
	}
	inspect("#", document)
}

func TestConfigurationCUEContainsNoOpenObjectEscapeHatches(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), "schema", "cue", "polaris.config.cue"))
	if err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{
		`(?m)^\s*\.\.\.\s*,?\s*$`,
		`\[_\]\s*:`,
		`(?m)\?:\s*_\s*$`,
	} {
		if match := regexp.MustCompile(pattern).Find(data); match != nil {
			t.Fatalf("CUE schema contains an open object escape hatch %q", match)
		}
	}
}

func assertConfigurations(t *testing.T, valid bool, configurations ...string) {
	t.Helper()
	schema := compileConfigSchema(t, repositoryRoot(t))
	for _, raw := range configurations {
		var instance any
		if err := json.Unmarshal([]byte(raw), &instance); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(instance); (err == nil) != valid {
			t.Errorf("schema accepts: %t, want %t: %s\n%v", err == nil, valid, raw, err)
		}
	}
}

func compileConfigSchema(t *testing.T, root string) *jsonschema.Schema {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	schema, err := compiler.Compile(filepath.Join(root, "schema", "polaris.config.schema.json"))
	if err != nil {
		t.Fatalf("compile configuration JSON Schema: %v", err)
	}
	return schema
}

func decodeYAMLAsJSONValue(path string) (any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var yamlValue any
	if err := yaml.Unmarshal(data, &yamlValue); err != nil {
		return nil, fmt.Errorf("decode YAML: %w", err)
	}
	encoded, err := json.Marshal(yamlValue)
	if err != nil {
		return nil, fmt.Errorf("normalize YAML: %w", err)
	}
	var jsonValue any
	if err := json.Unmarshal(encoded, &jsonValue); err != nil {
		return nil, fmt.Errorf("decode normalized JSON: %w", err)
	}
	return jsonValue, nil
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test source path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}
