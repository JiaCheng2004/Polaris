package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// loadFiles writes the files to a new directory and loads polaris.yaml. In the
// result, the files have their name without the directory.
func loadFiles(t *testing.T, files map[string]string) (cfg *Config, warnings string, problems string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, list, err := Load(filepath.Join(dir, "polaris.yaml"))
	if err != nil {
		problems = err.Error()
	}
	short := func(text string) string { return strings.ReplaceAll(text, dir+string(filepath.Separator), "") }
	return cfg, short(strings.Join(list, "\n")), short(problems)
}

// loadText loads a single file.
func loadText(t *testing.T, content string) (cfg *Config, warnings string, problems string) {
	t.Helper()
	return loadFiles(t, map[string]string{"polaris.yaml": content})
}

const staticAuth = `version: 3
runtime:
  auth:
    mode: static
    static_keys:
      - name: ops
        key_hash: sha256:0000000000000000000000000000000000000000000000000000000000000000
        allowed_models: ["*"]
providers:
  openai:
    models: {use: [gpt-6.2-sol]}
`

func TestLoadRejectsEmptyAndMismatchedSections(t *testing.T) {
	for name, test := range map[string]struct{ root, want string }{
		"empty runtime": {
			"version: 3\nimports: [auth.yaml]\nruntime:\n",
			"polaris.yaml:3: runtime has no value; set one or remove the key",
		},
		"tilde": {
			"version: 3\nimports: [auth.yaml]\nruntime: ~\n",
			"polaris.yaml:3: runtime has no value; set one or remove the key",
		},
		"empty auth": {
			"version: 3\nimports: [auth.yaml]\nruntime:\n  auth: null\n  server: {port: 8081}\n",
			"polaris.yaml:4: runtime.auth has no value; set one or remove the key",
		},
		"empty mode": {
			"version: 3\nimports: [auth.yaml]\nruntime:\n  auth:\n    mode:\n",
			"polaris.yaml:5: runtime.auth.mode has no value; set one or remove the key",
		},
		"empty providers": {
			"version: 3\nimports: [auth.yaml]\nproviders:\n",
			"polaris.yaml:3: providers has no value; set one or remove the key",
		},
		"empty list item": {
			"version: 3\nimports: [auth.yaml]\nruntime:\n  auth:\n    static_keys:\n      -\n",
			"polaris.yaml:6: runtime.auth.static_keys[0] has no value; set one or remove the key",
		},
		"empty import": {
			"version: 3\nimports:\n",
			"polaris.yaml:2: imports has no value; set one or remove the key",
		},
		"text over a map": {
			"version: 3\nimports: [auth.yaml]\nruntime: off\n",
			"polaris.yaml:3: runtime is a single value here but a map in auth.yaml:2",
		},
		"list over a map": {
			"version: 3\nimports: [auth.yaml]\nproviders: []\n",
			"polaris.yaml:3: providers is a list here but a map in auth.yaml:9",
		},
		"map over a value": {
			"version: 3\nimports: [auth.yaml]\nruntime: {auth: {mode: {name: none}}}\n",
			"polaris.yaml:3: runtime.auth.mode is a map here but a single value in auth.yaml:4",
		},
		"text without imports": {
			"version: 3\nproviders: {openai: {credentials: oops, transport: 5, models: {use: [gpt-6.2-sol]}}}\n",
			"the configuration has 2 problems:\n" +
				"polaris.yaml:2: providers.openai.credentials must be a map, not a single value\n" +
				"polaris.yaml:2: providers.openai.transport must be a map, not a single value",
		},
		"map for a list": {
			"version: 3\nruntime: {server: {cors: {allowed_origins: {a: b}}}}\n",
			"polaris.yaml:2: runtime.server.cors.allowed_origins must be a list, not a map",
		},
		"text for a list": {
			"version: 3\nimports: auth.yaml\n",
			"polaris.yaml:2: imports must be a list, not a single value",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, problems := loadFiles(t, map[string]string{"polaris.yaml": test.root, "auth.yaml": staticAuth})
			if problems != test.want {
				t.Errorf("problems:\n%s\nwant:\n%s", problems, test.want)
			}
		})
	}
}

func TestLoadReportsEmptySectionOfAnImport(t *testing.T) {
	_, _, problems := loadFiles(t, map[string]string{
		"polaris.yaml": "version: 3\nimports: [auth.yaml]\nruntime:\n  auth: {mode: none}\n",
		"auth.yaml":    "version: 3\nruntime:\n  auth:\n",
	})
	if want := "auth.yaml:3: runtime.auth has no value; set one or remove the key"; problems != want {
		t.Errorf("problems = %s, want %s", problems, want)
	}
}

func TestLoadReportsEveryProblemWithItsPlace(t *testing.T) {
	files := map[string]string{
		"polaris.yaml": `version: 3
imports:
  - providers/openai.yaml
runtime:
  server:
    prot: 9000
    port: 99999
  cache:
    driver: redis
  store:
    max_connections: many
routing:
  policies:
    - match: {model: "gpt-[34]*"}
      strategy: magic
`,
		"providers/openai.yaml": `version: 3
providers:
  openai:
    credentials: {api_keyy: sk-1}
    transport:
      base_url: ftp://api.example.com
    models:
      use: [gpt-6.2-soll]
`,
	}
	const want = `the configuration has 9 problems:
polaris.yaml:6: runtime.server.prot is not a known setting; did you mean port?
polaris.yaml:7: runtime.server.port must be between 1 and 65535, got 99999
polaris.yaml:8: runtime.cache.url is required when a Valkey-compatible cache is configured
polaris.yaml:11: runtime.store.max_connections must be a whole number of at most 64 bits, not the text "many"
polaris.yaml:14: routing.policies[0].match.model is invalid: pattern "gpt-[34]*" contains '['; '*' is the only wildcard
polaris.yaml:15: routing.policies[0].strategy "magic" is invalid; expected static, round_robin, least_latency, cost_optimized or adaptive
providers/openai.yaml:4: providers.openai.credentials.api_keyy is not a known setting; did you mean api_key?
providers/openai.yaml:6: providers.openai.transport.base_url must use one of the schemes http, https
providers/openai.yaml:8: providers.openai.models.use[0] names gpt-6.2-soll, which is not in the provider catalog and must define overrides.gpt-6.2-soll.modality; did you mean gpt-6.2-sol?`
	for range 20 {
		if _, _, problems := loadFiles(t, files); problems != want {
			t.Fatalf("problems:\n%s\nwant:\n%s", problems, want)
		}
	}
}

func TestLoadMergesFilesInOrder(t *testing.T) {
	cfg, warnings, problems := loadFiles(t, map[string]string{
		"polaris.yaml": "version: 3\nimports: [a.yaml, b/b.yaml]\nruntime: {server: {port: 1}}\n",
		"a.yaml":       "version: 3\nimports: [base.yaml]\nruntime: {server: {port: 2, host: a}, store: {dsn: a}}\n",
		"b/b.yaml":     "version: \"3\"\nimports: [../base.yaml]\nruntime: {server: {port: 3, host: b}}\nrouting: {aliases: {y: b/y}}\n",
		"base.yaml":    "version: 3.0\nruntime: {store: {dsn: base}, server: {cors: {allowed_origins: [x, y]}}}\nrouting: {aliases: {x: base/x}}\n",
	})
	const open = "polaris.yaml:3: runtime.auth.mode is none, so everybody who can reach b:1 may use the provider accounts of this gateway"
	if problems != "" || warnings != open {
		t.Fatalf("problems = %s, warnings = %s", problems, warnings)
	}
	// base.yaml is imported twice, so it is also laid over a.yaml.
	if cfg.Server.Port != 1 || cfg.Server.Host != "b" || cfg.Store.DSN != "base" {
		t.Errorf("server = %v, dsn = %s", cfg.Server, cfg.Store.DSN)
	}
	if len(cfg.Routing.Aliases) != 2 || len(cfg.Server.CORS.AllowedOrigins) != 2 {
		t.Errorf("aliases = %v, origins = %v", cfg.Routing.Aliases, cfg.Server.CORS.AllowedOrigins)
	}
}

func TestLoadRejectsUnusableFiles(t *testing.T) {
	for name, test := range map[string]struct{ content, want string }{
		"no version":        {"runtime: {}\n", "polaris.yaml: version is required and must be 3"},
		"empty file":        {"", "polaris.yaml: version is required and must be 3"},
		"only a comment":    {"# nothing\n", "polaris.yaml: version is required and must be 3"},
		"old version":       {"imports: []\nversion: 2\n", "polaris.yaml:2: version must be 3"},
		"fractional":        {"version: 3.7\n", "polaris.yaml:1: version must be 3"},
		"version is a list": {"version: [3]\n", "polaris.yaml:1: version must be 3"},
		"version is empty":  {"version:\n", "polaris.yaml: version is required and must be 3"},
		"second document":   {"version: 3\n---\nruntime: {auth: {mode: static}}\n", "polaris.yaml:2: starts a second YAML document; a configuration file holds one"},
		"list":              {"- version: 3\n", "polaris.yaml:1: a configuration file must be a map of settings"},
		"text":              {"version 3\n", "polaris.yaml:1: a configuration file must be a map of settings"},
		"no content":        {"---\n", "a configuration file must be a map of settings"},
		"unknown type":      {"!custom\nversion: 3\n", "a configuration file must be a map of settings"},
		"syntax":            {"version: 3\nruntime:\n  server: [\n", "polaris.yaml:"},
		"unknown alias":     {"version: 3\nruntime: *missing\n", "a text that begins with * has to stand in quotes"},
		"control character": {"version: 3\nruntime: \x01\n", "invalid YAML: control characters are not allowed"},
		"invalid UTF-8":     {"version: 3\nruntime: \xff\xfe\n", "invalid YAML:"},
		"blank import":      {"version: 3\nimports: [\" \"]\n", "polaris.yaml:2: imports[0] must be the path of a file"},
		"import map":        {"version: 3\nimports: [{path: x}]\n", "polaris.yaml:2: imports[0] must be the path of a file"},
		"missing import":    {"version: 3\nimports:\n  - missing.yaml\n", "polaris.yaml:3: read config missing.yaml: open missing.yaml: no such file or directory"},
		"directory import":  {"version: 3\nimports:\n  - .\n", "polaris.yaml:3: read config "},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, problems := loadText(t, test.content)
			if !strings.Contains(problems, test.want) {
				t.Errorf("problems = %s, want %s", problems, test.want)
			}
		})
	}
}

func TestLoadRejectsImportCycles(t *testing.T) {
	_, _, problems := loadFiles(t, map[string]string{
		"polaris.yaml": "version: 3\nimports: [a.yaml]\n",
		"a.yaml":       "version: 3\n\nimports: [./polaris.yaml]\n",
	})
	if want := "a.yaml:3: config import cycle includes polaris.yaml"; problems != want {
		t.Errorf("problems = %s, want %s", problems, want)
	}
	// The same file has two names here.
	path := filepath.Join(t.TempDir(), "polaris.yaml")
	if err := os.WriteFile(path, []byte("version: 3\nimports: [link.yaml]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(filepath.Dir(path), "link.yaml")); err != nil {
		t.Skip(err)
	}
	if _, _, err := Load(path); err == nil || !strings.Contains(err.Error(), "config import cycle includes") {
		t.Errorf("a link to the file itself gives %v", err)
	}
}

func TestLoadCountsAnUnreadableFileAmongTheProblems(t *testing.T) {
	_, _, problems := loadText(t, "version: 3\nruntime:\nimports: [~, missing.yaml]\n")
	const want = `the configuration has 3 problems:
polaris.yaml:3: read config missing.yaml: open missing.yaml: no such file or directory
polaris.yaml:2: runtime has no value; set one or remove the key
polaris.yaml:3: imports[0] has no value; set one or remove the key`
	if problems != want {
		t.Errorf("problems:\n%s\nwant:\n%s", problems, want)
	}
}

func TestLoadRejectsDuplicateKeys(t *testing.T) {
	t.Setenv("SAME", "chat")
	for name, test := range map[string]struct{ content, want string }{
		"top level":      {"version: 3\nrouting: {}\nrouting: {}\n", "polaris.yaml:3: routing is already set in line 2"},
		"nested":         {"version: 3\nruntime:\n  server:\n    port: 1\n    port: 2\n", "polaris.yaml:5: runtime.server.port is already set in line 4"},
		"different case": {"version: 3\nruntime:\n  server:\n    port: 1\n    Port: 2\n", "polaris.yaml:5: runtime.server.Port is not a known setting; did you mean port?"},
		"after expansion": {
			"version: 3\nrouting:\n  aliases:\n    chat: a/b\n    \"${SAME}\": a/c\n",
			"polaris.yaml:5: routing.aliases.${SAME} is already set in line 4",
		},
		"merge key":   {"version: 3\nrouting:\n  aliases:\n    <<: {a: b/c}\n    <<: {d: e/f}\n", "polaris.yaml:5: routing.aliases.<< is already set in line 4"},
		"key is null": {"version: 3\nrouting:\n  aliases:\n    ~: b/c\n", "polaris.yaml:4: routing.aliases has a key that is not text"},
		"key is list": {"version: 3\nrouting:\n  aliases:\n    ? [a]\n    : b/c\n", "polaris.yaml:4: routing.aliases has a key that is not text"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, problems := loadText(t, test.content); problems != test.want {
				t.Errorf("problems = %s, want %s", problems, test.want)
			}
		})
	}
}

func TestLoadResolvesAnchorsAndMergeKeys(t *testing.T) {
	cfg, _, problems := loadText(t, `version: 3
runtime:
  server:
    read_timeout: &slow 5m
    write_timeout: *slow
providers:
  openai:
    credentials: {api_key: k}
    transport: &transport {timeout: 10s, base_url: https://one.example}
    models: {use: [gpt-6.2-sol]}
  anthropic:
    credentials: {api_key: k}
    transport:
      <<: *transport
      timeout: 20s
    models: {use: &models [claude-sonnet-4-6]}
  deepseek:
    credentials: {api_key: k}
    transport:
      <<: [{timeout: 30s}, *transport]
    models: {use: [deepseek-v4-flash]}
`)
	if problems != "" {
		t.Fatal(problems)
	}
	if cfg.Server.ReadTimeout != cfg.Server.WriteTimeout || cfg.Server.WriteTimeout.String() != "5m0s" {
		t.Errorf("server = %v", cfg.Server)
	}
	for provider, want := range map[string]string{"openai": "10s", "anthropic": "20s", "deepseek": "30s"} {
		got := cfg.Providers[provider]
		if got.Timeout.String() != want || got.BaseURL != "https://one.example" {
			t.Errorf("%s: timeout = %s, base_url = %s, want %s", provider, got.Timeout, got.BaseURL, want)
		}
	}
}

func TestLoadRejectsBadAnchors(t *testing.T) {
	bomb := "version: 3\na0: &a0 [x, x, x, x, x, x, x, x, x, x]\n"
	for level := 1; level < 9; level++ {
		bomb += fmt.Sprintf("a%d: &a%d [%s*a%d]\n", level, level, strings.Repeat(fmt.Sprintf("*a%d, ", level-1), 9), level-1)
	}
	for name, test := range map[string]struct{ content, want string }{
		"contains itself": {"version: 3\nruntime: &a\n  server: *a\n", "nested more than 64 levels deep; an anchor may contain itself"},
		"multiplies":      {bomb, "exceeds 1000000 values"},
		"nested lists":    {"version: 3\nruntime: " + strings.Repeat("[", 100) + strings.Repeat("]", 100) + "\n", "nested more than 64 levels deep"},
		"merge of text":   {"version: 3\nruntime:\n  <<: text\n", "polaris.yaml:3: runtime.<< must refer to a map or a list of maps"},
		"merge of list":   {"version: 3\nruntime:\n  <<: [{}, text]\n", "polaris.yaml:3: runtime.<< must refer to a map or a list of maps"},
		"custom tag":      {"version: 3\nruntime: !secret {}\n", "polaris.yaml:2: runtime uses the YAML tag !secret, which is not supported"},
		"custom scalar":   {"version: 3\nruntime: !secret x\n", "polaris.yaml:2: runtime uses the YAML tag !secret, which is not supported"},
		"binary":          {"version: 3\nruntime: !!binary aGk=\n", "polaris.yaml:2: runtime uses the YAML tag !!binary, which is not supported"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, problems := loadText(t, test.content); !strings.Contains(problems, test.want) {
				t.Errorf("problems = %s, want %s", problems, test.want)
			}
		})
	}
}

func TestLoadExpandsReferences(t *testing.T) {
	t.Setenv("KEY", "0123")
	t.Setenv("STRUCTURE", "{a: 1}\nb: [2]")
	t.Setenv("NESTED", "${KEY}")
	t.Setenv("EMPTY", "")
	t.Setenv("PEPPER_ID", "2026")
	cfg, warnings, problems := loadText(t, `version: 3
runtime:
  auth:
    api_keys:
      peppers:
        ${PEPPER_ID}: ${KEY}
        twice: ${KEY}-${KEY}
        structure: ${STRUCTURE}
        nested: ${NESTED}
        empty: "${EMPTY}"
        quoted: '${KEY}'
        block: |
          ${KEY}
          end
        bare: $KEY
        unset: ${UNSET_A}${UNSET_A}
        again: ${UNSET_A}
        lower: ${key}
        fallback: ${KEY:-other}
`)
	if problems != "" {
		t.Fatal(problems)
	}
	for id, want := range map[string]string{
		"2026": "0123", "twice": "0123-0123", "structure": "{a: 1}\nb: [2]", "nested": "${KEY}", "empty": "",
		"quoted": "0123", "block": "0123\nend", "bare": "$KEY", "unset": "", "again": "", "lower": "${key}", "fallback": "${KEY:-other}",
	} {
		if got := cfg.Auth.APIKeys.Peppers[id]; got != want {
			t.Errorf("%s = %q, want %q", id, got, want)
		}
	}
	const advice = " contains ${ but only ${NAME} with capital letters, digits, and _ is replaced; the text is used as it is"
	const unset = " names the environment variable UNSET_A, which is not set"
	want := "polaris.yaml:16: runtime.auth.api_keys.peppers.unset" + unset + "\n" +
		"polaris.yaml:17: runtime.auth.api_keys.peppers.again" + unset + "\n" +
		"polaris.yaml:18: runtime.auth.api_keys.peppers.lower" + advice + "\n" +
		"polaris.yaml:19: runtime.auth.api_keys.peppers.fallback" + advice
	if warnings != want {
		t.Errorf("warnings:\n%s\nwant:\n%s", warnings, want)
	}
}

// Typing mistakes can turn a secret into the name of something.
func TestLoadDoesNotShowMisplacedSecrets(t *testing.T) {
	for credentials, want := range map[string]string{
		`{api_key:sk-secret}`:    "polaris.yaml:4: providers.openai.credentials.api_key has no value; a space must follow the colon",
		`{sk.secret.1: api_key}`: "polaris.yaml:4: providers.openai.credentials.? is not a known setting",
		`{api_kye: sk-secret}`:   "polaris.yaml:4: providers.openai.credentials.api_kye is not a known setting; did you mean api_key?",
		`{api_key: *sk-secret}`:  "polaris.yaml: invalid YAML: a text that begins with * has to stand in quotes, unless it names an anchor of the file",
		`{api_key: [sk-secret]}`: "polaris.yaml:4: providers.openai.credentials.api_key must be a single value, not a list",
		`sk-secret`:              "polaris.yaml:4: providers.openai.credentials must be a map, not a single value",
	} {
		_, warnings, problems := loadText(t, "version: 3\nproviders:\n  openai:\n    credentials: "+credentials+"\n    models: {use: [gpt-6.2-sol]}\n")
		if problems != want || warnings != "" {
			t.Errorf("%s: problems = %s, warnings = %s", credentials, problems, warnings)
		}
	}
}

// Quoted texts and variables that hold the content of a file can have white space around
// them. It would make a rule or a key useless without anybody noticing.
func TestLoadIgnoresSurroundingWhiteSpace(t *testing.T) {
	t.Setenv("KEY", " sk-1\n")
	t.Setenv("POLARIS_LOG_LEVEL", "debug\n")
	t.Setenv("POLARIS_TOKEN_SIGNING_KEY", strings.Repeat("0123456789abcdef", 2)+"\r\n")
	cfg, _, problems := loadText(t, `version: 3
runtime:
  guardrails:
    enabled: true
    policies:
      - {name: " a ", phase: "both ", action: " block", fail_mode: closed, match: {model: " * "}, detectors: {" pii ": {types: [" email"]}}}
providers:
  openai:
    credentials: {api_key: "${KEY}"}
    models: {use: [" gpt-6.2-sol "]}
routing:
  aliases: {" assistant ": " openai/gpt-6.2-sol "}
`)
	if problems != "" {
		t.Fatal(problems)
	}
	policy := cfg.Guardrails.Policies[0]
	if policy.Name != "a" || policy.Phase != "both" || policy.Match.Model != "*" || policy.Detectors["pii"].Types[0] != "email" {
		t.Errorf("policy = %+v", policy)
	}
	if key := cfg.Providers["openai"].APIKey; key != "sk-1" {
		t.Errorf("key = %q", key)
	}
	if target := cfg.Routing.Aliases["assistant"]; target != "openai/gpt-6.2-sol" {
		t.Errorf("aliases = %q", cfg.Routing.Aliases)
	}
	if level, key := cfg.Observability.Logging.Level, cfg.Security.TokenSigning.Keys["primary"]; level != "debug" || len(key) != 32 {
		t.Errorf("level = %q, key = %q", level, key)
	}
}

// Files, realtime sessions, and videos work without a key for their tokens, but only in
// evaluation, and what was signed survives a reload.
func TestEvaluationHasASigningKeyOfItsOwn(t *testing.T) {
	signing := func(content string) (KeySetConfig, string) {
		cfg, _, problems := loadText(t, "version: 3\n"+content)
		if cfg == nil {
			return KeySetConfig{}, problems
		}
		return cfg.Security.TokenSigning, problems
	}
	first, problems := signing("runtime: {auth: {mode: none}}")
	if key := first.Keys[first.ActiveKeyID]; problems != "" || len(key) < 32 {
		t.Errorf("signing = %+v, problems = %s", first, problems)
	}
	if again, _ := signing("runtime: {auth: {mode: none}}"); !reflect.DeepEqual(again, first) {
		t.Errorf("the key changed from %+v to %+v", first, again)
	}
	named := KeySetConfig{ActiveKeyID: "a", Keys: map[string]string{"a": strings.Repeat("k", 32)}}
	if got, problems := signing(`runtime: {security: {token_signing: {active_key_id: a, keys: {a: kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk}}}}`); !reflect.DeepEqual(got, named) {
		t.Errorf("signing = %+v, problems = %s", got, problems)
	}
	for _, incomplete := range []string{
		"runtime: {security: {token_signing: {active_key_id: a}}}",
		"runtime: {security: {token_signing: {keys: {a: kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk}}}}",
		"runtime: {deployment: {profile: production}}",
	} {
		if _, problems := signing(incomplete); !strings.Contains(problems, "runtime.security.token_signing") {
			t.Errorf("%s: problems = %s", incomplete, problems)
		}
	}
}

// An address can contain a password, so no problem quotes one.
func TestLoadDoesNotShowPasswordsOfAddresses(t *testing.T) {
	for _, rule := range []rule{
		{at: "runtime.store.dsn", value: `"postgres://polaris:hunter2%zz@db.example.com/polaris"`},
		{at: "runtime.store.dsn", value: `"postgres://polaris:hunter2@db.example.com/polaris?sslmode=disable"`},
		{at: "runtime.cache.url", value: `"rediss://:hunter2%zz@cache.example.com"`},
		{at: "runtime.cache.url", value: `"redis://:hunter2@cache.example.com"`},
		{at: "runtime.files.storage.s3.endpoint", value: `"https://user:hunter2@s3.example.com"`},
		{at: "runtime.observability.traces.endpoint", value: `"https://user:hunter2@collector.example.com"`},
		{at: "runtime.guardrails.policies.0.detectors.webhook.url", value: `"https://user:hunter2@guard.example.com"`},
		{at: "providers.openai.transport", value: `{base_url: "https://user:hunter2@api.example.com"}`},
		{at: "providers.openai.transport", value: `{files_base_url: "https://user:hunter2%zz@api.example.com"}`},
		{at: "providers.openai.models.overrides.talk.realtime_session.url", value: `"wss://user:hunter2@api.example.com"`},
	} {
		encoded, err := yaml.Marshal(changed(t, completeProduction, rule))
		if err != nil {
			t.Fatal(err)
		}
		_, warnings, problems := loadText(t, string(encoded))
		if problems == "" || strings.Contains(warnings+problems, "hunter2") {
			t.Errorf("%s: %s: warnings = %s, problems = %s", rule.at, rule.value, warnings, problems)
		}
	}
}

func TestLoadDoesNotShowTheValueOfAVariable(t *testing.T) {
	t.Setenv("LEAK", "very-secret")
	t.Setenv("POLARIS_PORT", "very-secret")
	_, _, problems := loadText(t, `version: 3
runtime:
  server: {read_timeout: "${LEAK}", max_header_bytes: "${LEAK}"}
  files: {enabled: "${LEAK}"}
  observability: {traces: {sample_ratio: "${LEAK}"}}
`)
	const want = `the configuration has 5 problems:
polaris.yaml:3: runtime.server.max_header_bytes must be a whole number of at most 64 bits; the text from ${LEAK} cannot be used
polaris.yaml:3: runtime.server.read_timeout must be a duration with a unit, such as 30s or 5m; the text from ${LEAK} cannot be used
polaris.yaml:4: runtime.files.enabled must be true or false; the text from ${LEAK} cannot be used
polaris.yaml:5: runtime.observability.traces.sample_ratio must be a finite number; the text from ${LEAK} cannot be used
POLARIS_PORT: runtime.server.port must be a whole number of at most 64 bits`
	if problems != want {
		t.Errorf("problems:\n%s\nwant:\n%s", problems, want)
	}
}

func TestLoadBoundsWhatItReads(t *testing.T) {
	t.Run("file of the largest size", func(t *testing.T) {
		content := "version: 3\n#"
		_, _, problems := loadText(t, content+strings.Repeat("x", int(maxConfigFileBytes)-len(content)))
		if problems != "" {
			t.Error(problems)
		}
		_, _, problems = loadText(t, content+strings.Repeat("x", int(maxConfigFileBytes)-len(content)+1))
		if want := fmt.Sprintf("config polaris.yaml exceeds %d bytes", maxConfigFileBytes); problems != want {
			t.Errorf("problems = %.200s, want %s", problems, want)
		}
	})
	t.Run("depth of imports", func(t *testing.T) {
		load := func(depth int) string {
			files := map[string]string{fmt.Sprintf("%d.yaml", depth): "version: 3\n"}
			for level := range depth {
				files[fmt.Sprintf("%d.yaml", level)] = fmt.Sprintf("version: 3\nimports: [%d.yaml]\n", level+1)
			}
			files["polaris.yaml"] = files["0.yaml"]
			_, _, problems := loadFiles(t, files)
			return problems
		}
		if problems := load(maxConfigImportDepth); problems != "" {
			t.Error(problems)
		}
		want := fmt.Sprintf("%d.yaml:2: config import depth exceeds %d at %d.yaml", maxConfigImportDepth, maxConfigImportDepth, maxConfigImportDepth+1)
		if problems := load(maxConfigImportDepth + 1); problems != want {
			t.Errorf("problems = %s, want %s", problems, want)
		}
	})
	t.Run("many settings", func(t *testing.T) {
		var content strings.Builder
		content.WriteString("version: 3\nproviders:\n  openai:\n    models:\n      overrides:\n")
		for index := range 20_000 {
			fmt.Fprintf(&content, "        model-%05d: {modality: chat, capabilities: [streaming], context_window: 128000}\n", index)
		}
		cfg, _, problems := loadText(t, content.String())
		if problems != "" || len(cfg.Providers["openai"].Models) != 20_000 {
			t.Errorf("problems = %.200s", problems)
		}
	})
	t.Run("expanded text", func(t *testing.T) {
		t.Setenv("BIG", strings.Repeat("x", 100_000))
		_, _, problems := loadText(t, "version: 3\nruntime: {store: {dsn: \""+strings.Repeat("${BIG}", 100)+"\"}}\n")
		if want := fmt.Sprintf("expanded config polaris.yaml exceeds %d bytes", maxExpandedConfigBytes); problems != want {
			t.Errorf("problems = %.200s, want %s", problems, want)
		}
	})
	t.Run("number of files", func(t *testing.T) {
		// Every import counts, also the same file again.
		imports := strings.Repeat("  - empty.yaml\n", maxConfigFiles)
		_, _, problems := loadFiles(t, map[string]string{"polaris.yaml": "version: 3\nimports:\n" + imports, "empty.yaml": "version: 3\n"})
		if want := fmt.Sprintf("polaris.yaml:%d: config imports exceed %d files", maxConfigFiles+2, maxConfigFiles); problems != want {
			t.Errorf("problems = %s, want %s", problems, want)
		}
	})
	t.Run("total size", func(t *testing.T) {
		// A file counts with its size or with its expanded text, whichever is larger.
		t.Setenv("BIG", strings.Repeat("x", 1_000_000))
		files := map[string]string{
			"expanded.yaml": "version: 3\nruntime: {store: {dsn: \"" + strings.Repeat("${BIG}", 8) + "\"}}\n",
			"large.yaml":    "version: 3\n#" + strings.Repeat("x", 3<<20),
		}
		load := func(imports string) string {
			files["polaris.yaml"] = "version: 3\nimports: [" + imports + "]\n"
			_, _, problems := loadFiles(t, files)
			return problems
		}
		const fits = "expanded.yaml, expanded.yaml, expanded.yaml, expanded.yaml"
		if problems := load(fits); problems != "" {
			t.Errorf("problems = %.200s", problems)
		}
		want := fmt.Sprintf("polaris.yaml:2: config imports exceed %d total bytes", maxTotalConfigBytes)
		if problems := load(fits + ", large.yaml"); problems != want {
			t.Errorf("problems = %.200s, want %s", problems, want)
		}
	})
}

func TestConfigFilesListsEveryFileOnce(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"polaris.yaml": "version: 3\nimports: [a.yaml, b.yaml]\nruntime: 5\nunknown: true\n",
		"a.yaml":       "version: 3\nimports: [base.yaml]\n",
		"b.yaml":       "version: 3\nimports: [base.yaml, " + filepath.Join(dir, "absolute.yaml") + "]\n",
		"base.yaml":    "version: 3\n", "absolute.yaml": "version: 3\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := ConfigFiles(filepath.Join(dir, "polaris.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, file := range files {
		names = append(names, filepath.Base(file))
	}
	if got, want := strings.Join(names, " "), "polaris.yaml a.yaml base.yaml b.yaml absolute.yaml"; got != want {
		t.Errorf("files = %s, want %s", got, want)
	}
}
