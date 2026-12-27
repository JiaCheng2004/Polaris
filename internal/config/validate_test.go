package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestDefaultConfigurationIsValid(t *testing.T) {
	cfg := Default()
	if err := Validate(&cfg); err != nil {
		t.Error(err)
	}
	cors := cfg.Server.CORS
	// PATCH /v1/budgets/{id} exists, so browsers must be allowed to send it.
	if !slices.Contains(cors.AllowedMethods, "PATCH") || slices.Contains(cors.AllowedHeaders, "X-Polaris-Admin-Key") {
		t.Errorf("cors = %+v", cors)
	}
}

func TestLoadChecksKeyHashes(t *testing.T) {
	const good = "sha256:ab00000000000000000000000000000000000000000000000000000000000000"
	load := func(hashes ...string) (string, string) {
		keys := ""
		for index, hash := range hashes {
			keys += fmt.Sprintf("      - {name: key-%d, key_hash: %q, allowed_models: [\"*\"]}\n", index, hash)
		}
		_, warnings, problems := loadText(t, "version: 3\nruntime:\n  auth:\n    mode: static\n    static_keys:\n"+keys)
		return warnings, problems
	}
	const useless = "polaris.yaml:6: runtime.auth.static_keys[0].key_hash can never match a key"
	for name, test := range map[string]struct {
		hashes            []string
		warnings, problem string
	}{
		"valid":            {hashes: []string{good}},
		"plain text":       {hashes: []string{"polaris-key"}, problem: "polaris.yaml:6: runtime.auth.static_keys[0].key_hash must use the sha256: prefix"},
		"empty":            {hashes: []string{""}, problem: "polaris.yaml:6: runtime.auth.static_keys[0].key_hash is required"},
		"not hexadecimal":  {hashes: []string{"sha256:nothex"}, warnings: useless},
		"upper case":       {hashes: []string{strings.Replace(good, "ab", "AB", 1)}, warnings: useless},
		"too long":         {hashes: []string{good + "00"}, warnings: useless},
		"the same twice":   {hashes: []string{good, good}, problem: `polaris.yaml:7: runtime.auth.static_keys[1].key_hash is already used by the key "key-0"`},
		"different hashes": {hashes: []string{good, strings.Replace(good, "ab", "ac", 1)}},
	} {
		t.Run(name, func(t *testing.T) {
			warnings, problems := load(test.hashes...)
			if !strings.HasPrefix(warnings, test.warnings) || (test.warnings == "") != (warnings == "") || problems != test.problem {
				t.Errorf("warnings = %s, problems = %s", warnings, problems)
			}
		})
	}
}

func TestLoadChecksModelPatterns(t *testing.T) {
	load := func(pattern string) string {
		_, _, problems := loadText(t, fmt.Sprintf(`version: 3
runtime:
  guardrails:
    policies:
      - {name: a, phase: both, action: block, fail_mode: closed, match: {model: %[1]q}, detectors: {pii: {}}}
routing:
  policies:
    - {match: {model: %[1]q}, strategy: static}
`, pattern))
		return problems
	}
	for _, pattern := range []string{"*", "openai/*", "*/gpt-6.2-sol", "openai/gpt-6.2-sol", "*4o*", "**", "accounts/fireworks/models/*"} {
		if problems := load(pattern); problems != "" {
			t.Errorf("%q: %s", pattern, problems)
		}
	}
	for _, pattern := range []string{"gpt-?", "gpt-[34]", "{a,b}", `openai\/gpt`, "a\tb"} {
		problems := load(pattern)
		for _, want := range []string{"runtime.guardrails.policies[0].match.model is invalid:", "routing.policies[0].match.model is invalid:"} {
			if !strings.Contains(problems, want) {
				t.Errorf("%q: problems = %s, want %s", pattern, problems, want)
			}
		}
	}
	// A route policy without a model applies to all models. A guardrail policy
	// has to say so.
	if problems := load(""); problems != "polaris.yaml:5: runtime.guardrails.policies[0].match.model is required; use * for all models" {
		t.Errorf("problems = %s", problems)
	}
}

// The key still works for its other models, so this is only a warning.
func TestLoadWarnsAboutAllowedModelsThatMatchNothing(t *testing.T) {
	_, warnings, problems := loadText(t, `version: 3
runtime:
  auth:
    mode: static
    static_keys:
      - name: a
        key_hash: "sha256:ab00000000000000000000000000000000000000000000000000000000000000"
        allowed_models:
          - openai/*
          - openai/gpt-?
          - "anthropic/[a-z]*"
`)
	if problems != "" {
		t.Error(problems)
	}
	for _, want := range []string{
		"polaris.yaml:10: runtime.auth.static_keys[0].allowed_models[1] can never match a model: ",
		"polaris.yaml:11: runtime.auth.static_keys[0].allowed_models[2] can never match a model: ",
	} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings = %s, want %s", warnings, want)
		}
	}
	if strings.Count(warnings, "\n") != 1 {
		t.Errorf("warnings = %s, want two", warnings)
	}
}

func TestProblemsNameTheKeysOfTheFile(t *testing.T) {
	_, _, problems := loadText(t, `version: 3
runtime:
  files:
    storage:
      blob_store: none
      retained_authorities:
        - {blob_store: disk, deployment_id: Old_Store}
providers:
  openai:
    deployment_id: "not valid"
    billing: {tier: cheap}
    transport: {base_url: "http://api.example.com", retry: {max_attempts: 99}}
    cleanup_authorities:
      - {deployment_id: old, credentials: {api_key: ""}, transport: {timeout: -1s}}
    models: {use: [gpt-6.2-sol], overrides: {gpt-6.2-sol: {context_window: 1000, max_output_tokens: 1001}}}
`)
	want := `the configuration has 9 problems:
polaris.yaml:7: runtime.files.storage.retained_authorities[0].deployment_id must match ^[a-z0-9][a-z0-9._-]{0,63}$
polaris.yaml:7: runtime.files.storage.retained_authorities[0].disk_path is required when blob_store=disk
polaris.yaml:10: providers.openai.deployment_id must match ^[a-z0-9][a-z0-9._-]{0,63}$
polaris.yaml:11: providers.openai.billing.tier "cheap" is invalid; expected batch, flex, priority or standard
polaris.yaml:12: providers.openai.transport.base_url may use an insecure scheme only for a loopback host in evaluation
polaris.yaml:12: providers.openai.transport.retry.max_attempts must be between zero and reliability.attempt_budget.max_attempts
polaris.yaml:14: providers.openai.cleanup_authorities[0].credentials must provide api_key for the openai provider family
polaris.yaml:14: providers.openai.cleanup_authorities[0].transport.timeout must not be negative
polaris.yaml:15: providers.openai.models.overrides.gpt-6.2-sol.max_output_tokens must not exceed context_window`
	if problems != want {
		t.Errorf("problems:\n%s\nwant:\n%s", problems, want)
	}
}

func TestLoadReportsAMissingSettingAtItsSection(t *testing.T) {
	_, _, problems := loadText(t, `version: 3

runtime:
  auth:
    mode: external
  observability:
    traces:
      enabled: true
providers:
  openai: {}
`)
	want := `the configuration has 3 problems:
polaris.yaml:4: runtime.auth.external.shared_secret is required when auth.mode=external
polaris.yaml:7: runtime.observability.traces.endpoint is required when traces are enabled
polaris.yaml:10: providers.openai.models is required`
	if problems != want {
		t.Errorf("problems:\n%s\nwant:\n%s", problems, want)
	}
}
