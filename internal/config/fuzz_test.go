package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// FuzzLoad loads two files, of which the first can import the second. Whatever
// they contain, loading must end the same way every time, a problem must name its
// place, and an accepted file must not contain anything that has no effect.
func FuzzLoad(f *testing.F) {
	f.Setenv("FUZZ_TEXT", "${FUZZ_TEXT}: [a, {b: c}]\n- d: 1")
	f.Setenv("FUZZ_SWITCH", "true")
	for _, seed := range [][2]string{
		{"", ""},
		{"---", ""},
		{"!custom\nversion: 3", ""},
		{"version: 3\nproviders: {openai: {enabled: false, models: {overrides: {gpt-9: {modls: 1}}}}}", ""},
		{"version: 3", ""},
		{"version: 3\nimports: [other.yaml]\nruntime: {server: }", "version: 3\nruntime: {server: {port: 8081}}"},
		{"version: 3\nimports: [other.yaml, ./other.yaml]\nruntime: {server: {port: 8080}}", "version: 3.0\nruntime: {server: {port: 8081, host: 127.0.0.1}}"},
		{"version: 3\nimports: [polaris.yaml]", ""},
		{"version: 3\nimports: [other.yaml, null, 7]", "version: 3\nimports: [polaris.yaml]"},
		{"version: 3\nimports: [other.yaml]\nruntime: []", "version: 3\nruntime: {}"},
		{"version: 3\nruntime: {server: {port: 1, port: 2}}", ""},
		{"version: 3\n---\nversion: 3", ""},
		{"version: 3\nruntime: &a {server: *a}", ""},
		{"version: 3\nruntime: {reliability: {breaker_defaults: {error_rate: .nan, min_samples: 1e2}}}", ""},
		{"version: 3\nrouting: {policies: [{strategy: adaptive, weights: {success: .inf}}]}", ""},
		{"version: 3\nruntime: {reliability: {retry_budget_ratio: -.inf, attempt_budget: {request_deadline: 1e400}}}", ""},
		{"version: 3\nruntime: {server: {max_body_bytes: 0x7fffffffffffffff, port: 0o17, host: 012345678901}}", ""},
		{"version: 3\nruntime:\n  files:\n    enabled: ${FUZZ_SWITCH}\n  store:\n    dsn: ${FUZZ_TEXT}\n  ${FUZZ_TEXT}: 1", "version: 3"},
		{"version: 3\nruntime:\n  files:\n    enabled: ${FUZZ_SWITCH}\n  store:\n    dsn: ${FUZZ_TEXT}", ""},
		{"version: 3\nruntime: {store: {dsn: \"${MISSING_VARIABLE} ${lower} $$ ${\"}}", ""},
		{"version: 3\nruntime: {auth: {admin_key_hash: \"\"}, tools: {local: {}}, cache: {response_cache: {semantic: {embedder: registry}}}}", ""},
		{"version: 3\r\nruntime:\r\n  server:\r\n\tport: 1", "\xef\xbb\xbfversion: 3"},
		{"version: 3\nruntime: {server: {host: !!binary aGk=, port: !!str 80}, store: !custom {}}", ""},
		{`version: 3
imports: [other.yaml]
runtime:
  server: &server
    port: 8443
    cors: {allowed_origins: ["https://app.example.com", "http://localhost:*"]}
  auth:
    mode: static
    static_keys:
      - &key {name: a, key_hash: "sha256:0000000000000000000000000000000000000000000000000000000000000000", allowed_models: [openai/*], rate_limit: 5/min}
      - <<: [*key, {name: ignored}]
        key_hash: "sha256:1111111111111111111111111111111111111111111111111111111111111111"
  guardrails:
    enabled: true
    policies:
      - name: a
        phase: both
        action: redact
        fail_mode: closed
        match: {model: "*"}
        detectors: {secrets: {types: [jwt]}, content: {terms: [x]}, webhook: {url: "https://example.com", timeout_ms: 9}}
  files:
    storage:
      blob_store: s3
      deployment_id: files
      s3: {endpoint: s3.example.com, bucket: b, access_key_id: a, secret_access_key: s}
      retained_authorities: [{blob_store: disk, deployment_id: old, disk_path: ./old}]
`, `version: 3
providers:
  openai:
    deployment_id: openai-new
    credentials: {api_key: k}
    billing: {tier: flex}
    transport: {base_url: "https://api.openai.com/v1", timeout: 1m, retry: {max_attempts: 2, initial_delay: 1s}}
    models:
      use: [gpt-6.2-sol, own]
      overrides: {own: {modality: chat, capabilities: [streaming], context_window: 10, max_output_tokens: 5}}
    cleanup_authorities: [{deployment_id: openai-old, credentials: {api_key: k}}]
    runtime_authorities: [{deployment_id: openai-old, retain_until: "2020-01-01T00:00:00Z", credentials: {api_key: k}, models: {use: [gpt-6.2-sol]}}]
routing:
  aliases: {chat: openai/gpt-6.2-sol}
  selectors: {tools: {modality: chat, capabilities: [function_calling], providers: [openai]}}
  fallbacks: [{from: openai/gpt-6.2-sol, to: [openai/own]}]
  policies: [{match: {model: openai/*}, strategy: adaptive, weights: {success: 1, latency: 0.5, cost: 0}, hedge: {delay_ms: 100, max_extra: 1}}]
`},
	} {
		f.Add(seed[0], seed[1])
	}

	schema := readSchema(f)
	dir := f.TempDir()
	path := filepath.Join(dir, "polaris.yaml")
	f.Fuzz(func(t *testing.T, content, imported string) {
		for name, content := range map[string]string{"polaris.yaml": content, "other.yaml": imported} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cfg, warnings, err := Load(path)
		again, warningsAgain, errAgain := Load(path)
		if fmt.Sprint(err) != fmt.Sprint(errAgain) || !slices.Equal(warnings, warningsAgain) || !reflect.DeepEqual(cfg, again) {
			t.Fatalf("the second load ended differently:\n%v\n%v\n%v\n%v", err, errAgain, warnings, warningsAgain)
		}
		if err != nil {
			checkPlaces(t, dir, err.Error())
			return
		}
		if _, err := json.Marshal(cfg); err != nil {
			t.Error(err)
		}
		accepted := acceptedFile{schemaComparison{t: t, definitions: schema["$defs"].(schemaNode)}, strings.Join(warnings, "\n")}
		accepted.check(schema, content)
	})
}

var writtenPlace = regexp.MustCompile(`(?m)^(.*\.yaml):(\d+): `)

// checkPlaces checks that an error names a line that exists.
func checkPlaces(t *testing.T, dir, problems string) {
	t.Helper()
	if !strings.Contains(problems, dir) {
		t.Errorf("no file is named: %s", problems)
	}
	for _, place := range writtenPlace.FindAllStringSubmatch(problems, -1) {
		data, err := os.ReadFile(place[1])
		if err != nil {
			continue // a key of the file can look like a place
		}
		breaks := regexp.MustCompile("\r\n|[\r\n\u0085\u2028\u2029]").FindAllString(string(data), -1)
		// Something missing at the end of a file belongs to the line after it.
		if line, _ := strconv.Atoi(place[2]); line < 1 || line > len(breaks)+2 {
			t.Errorf("the file has no line %d: %s", line, problems)
		}
	}
}

// acceptedFile reads a file that was accepted with the YAML library alone, and
// compares it with the JSON Schema.
type acceptedFile struct {
	schemaComparison
	warnings string
}

func (f acceptedFile) check(schema schemaNode, content string) {
	decoder := yaml.NewDecoder(strings.NewReader(content))
	var document, second yaml.Node
	if err := decoder.Decode(&document); err != nil {
		f.t.Fatal(err)
	}
	if err := decoder.Decode(&second); !errors.Is(err, io.EOF) {
		f.t.Errorf("a second document was ignored: %v", err)
	}
	f.value("", schema, document.Content[0])
}

func (f acceptedFile) value(path string, schema schemaNode, value *yaml.Node) {
	if value.Kind == yaml.AliasNode {
		value = value.Alias
	}
	schema = f.resolve(schema)
	switch value.Kind {
	case yaml.MappingNode:
		seen := map[string]bool{}
		for index := 0; index < len(value.Content); index += 2 {
			key, value := value.Content[index], value.Content[index+1]
			if key.Kind == yaml.AliasNode {
				key = key.Alias
			}
			if seen[key.Value] {
				f.errorf(path, "contains %q twice", key.Value)
			}
			seen[key.Value] = true
			if key.ShortTag() == "!!merge" {
				f.inherited(path, schema, value)
				continue
			}
			name := expandReferences(key.Value, func(string) {})
			if property := settingIn(schema, name); property != nil {
				f.value(join(path, name), property, value)
			} else if !strings.Contains(f.warnings, join(path, name)+" has no effect") {
				f.errorf(join(path, name), "is not a setting")
			}
		}
	case yaml.SequenceNode:
		items, isList := schema["items"].(schemaNode)
		if !isList {
			f.errorf(path, "is a list")
		}
		for index, element := range value.Content {
			f.value(item(path, index), items, element)
		}
	default:
		if value.ShortTag() == "!!null" {
			f.errorf(path, "has no value")
		}
	}
}

func (f acceptedFile) inherited(path string, schema schemaNode, value *yaml.Node) {
	if value.Kind == yaml.AliasNode {
		value = value.Alias
	}
	if value.Kind != yaml.SequenceNode {
		f.value(path, schema, value)
		return
	}
	for _, base := range value.Content {
		f.value(path, schema, base)
	}
}

func settingIn(schema schemaNode, name string) schemaNode {
	properties, _ := schema["properties"].(schemaNode)
	if property, ok := properties[name].(schemaNode); ok {
		return property
	}
	every, _ := schema["additionalProperties"].(schemaNode)
	return every
}
