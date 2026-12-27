package config

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/provider/catalog"
)

func TestLoadReportsOverridesWithoutEffect(t *testing.T) {
	const imported = `version: 3
providers:
  openai:
    models:
      use: [gpt-6.2-sol, gpt-6-luna]
      overrides:
        gpt-6.2-sol: {context_window: 200000}
        gpt-6-luna: {context_window: 300000}
`
	for name, test := range map[string]struct{ root, openai, want string }{
		"same file": {
			root: "version: 3\nproviders:\n  openai:\n    models:\n      use: [gpt-6.2-sol]\n      overrides:\n        gpt-6.2-soll: {context_window: 1}\n",
			want: "polaris.yaml:7: providers.openai.models.overrides.gpt-6.2-soll has no effect because providers.openai.models.use does not list the model; did you mean gpt-6.2-sol?",
		},
		"over an import": {
			root:   "version: 3\nimports: [openai.yaml]\nproviders: {openai: {models: {overrides: {gpt-6luna: {context_window: 1}}}}}\n",
			openai: imported,
			want:   "polaris.yaml:3: providers.openai.models.overrides.gpt-6luna has no effect because providers.openai.models.use does not list the model; did you mean gpt-6-luna?",
		},
		"shorter list over an import": {
			root:   "version: 3\nimports: [openai.yaml]\nproviders: {openai: {models: {use: [gpt-6.2-sol]}}}\n",
			openai: imported,
		},
		"unknown key below a shorter list": {
			root:   "version: 3\nimports: [openai.yaml]\nproviders: {openai: {models: {use: [gpt-6.2-sol]}}}\n",
			openai: strings.Replace(imported, "gpt-6-luna: {context_window", "gpt-6-luna: {context_windov", 1),
			want:   "openai.yaml:8: providers.openai.models.overrides.gpt-6-luna.context_windov is not a known setting; did you mean context_window?",
		},
		"one import next to another": {
			root:   "version: 3\nimports: [openai.yaml, more.yaml]\n",
			openai: imported,
			want:   "more.yaml:2: providers.openai.models.overrides.o7-research has no effect because providers.openai.models.use does not list the model",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, problems := loadFiles(t, map[string]string{
				"polaris.yaml": test.root, "openai.yaml": test.openai,
				"more.yaml": "version: 3\nproviders: {openai: {models: {overrides: {o7-research: {modality: chat}}}}}\n",
			})
			if problems != test.want {
				t.Errorf("problems = %s, want %s", problems, test.want)
			}
		})
	}
}

func TestLoadCompletesModelsFromTheCatalog(t *testing.T) {
	cfg, _, problems := loadText(t, `version: 3
providers:
  anthropic:
    models:
      use: [claude-sonnet-4-6, " claude-opus-4-6 "]
      overrides:
        claude-sonnet-4-6: {max_output_tokens: 0, capabilities: [streaming]}
  openai:
    models:
      overrides:
        gpt-6.2-sol: {}
        private: {modality: chat}
`)
	if problems != "" {
		t.Fatal(problems)
	}
	models, err := catalog.Default()
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := models.Lookup("anthropic/claude-sonnet-4-6")
	sonnet := cfg.Providers["anthropic"].Models["claude-sonnet-4-6"]
	if sonnet.MaxOutputTokens != 0 || len(sonnet.Capabilities) != 1 || sonnet.ContextWindow != entry.ContextWindow {
		t.Errorf("claude-sonnet-4-6 = %+v", sonnet)
	}
	if len(cfg.Providers["anthropic"].Models) != 2 || cfg.Providers["anthropic"].Models["claude-opus-4-6"].Modality != "chat" {
		t.Errorf("anthropic models = %v", cfg.Providers["anthropic"].Models)
	}
	if len(cfg.Providers["openai"].Models) != 2 || cfg.Providers["openai"].Models["gpt-6.2-sol"].Modality != "chat" {
		t.Errorf("openai models = %v", cfg.Providers["openai"].Models)
	}
	sonnet.Capabilities = append(sonnet.Capabilities[:0], "changed")
	cfg.Providers["anthropic"].Models["claude-opus-4-6"].Capabilities[0] = "changed"
	if other, _ := models.Lookup("anthropic/claude-opus-4-6"); other.Capabilities[0] == "changed" {
		t.Error("the configuration shares memory with the catalog")
	}
}

func TestLoadSkipsDisabledProviders(t *testing.T) {
	cfg, warnings, problems := loadText(t, `version: 3
providers:
  openai: {enabled: false, credentials: {}, models: {use: [gpt-9]}, cleanup_authorities: []}
  anthropic: {enabled: true, models: {use: [claude-sonnet-4-6]}}
routing:
  fallbacks: [{from: anthropic/claude-sonnet-4-6, to: [openai/gpt-9]}]
`)
	if problems != "" || len(cfg.Providers) != 1 {
		t.Errorf("providers = %v, problems = %s", cfg.Providers, problems)
	}
	if want := "polaris.yaml:6: routing.fallbacks[0].to[0] refers to openai/gpt-9, whose provider is disabled"; warnings != want {
		t.Errorf("warnings = %s, want %s", warnings, want)
	}
	// Unknown keys are mistakes in a disabled provider too.
	for name, settings := range map[string]string{
		"provider":        "modls: {}",
		"override":        "models: {use: [gpt-9], overrides: {gpt-9: {modls: 1}}}",
		"unused override": "models: {use: [gpt-9], overrides: {gpt-8: {modls: 1}}}",
		"authority":       "runtime_authorities: [{deployment_id: old, models: {overrides: {gpt-9: {modls: 1}}}}]",
	} {
		_, _, problems := loadText(t, "version: 3\nproviders: {openai: {enabled: false, "+settings+"}}\n")
		if !strings.Contains(problems, "modls is not a known setting") {
			t.Errorf("%s: problems = %q", name, problems)
		}
	}
}

// The shipped files name the variables of all providers. Only somebody who has set some of
// a provider's variables has forgotten the others.
func TestLoadNamesForgottenCredentials(t *testing.T) {
	t.Setenv("SET", "value")
	const bedrock = "polaris.yaml:4: providers.bedrock.credentials.%s names the environment variable UNSET, which is not set"
	for name, test := range map[string]struct{ settings, want string }{
		"no provider's account":  {"credentials: {access_key_id: '${UNSET}', access_key_secret: '${UNSET}', location: '${UNSET}'}", ""},
		"a part of the account":  {"credentials: {access_key_id: '${SET}', access_key_secret: '${SET}', session_token: '${UNSET}', location: '${SET}'}", fmt.Sprintf(bedrock, "session_token")},
		"only the region":        {"credentials: {access_key_id: '${UNSET}', location: '${SET}'}", fmt.Sprintf(bedrock, "access_key_id")},
		"a provider that is off": {"enabled: false, credentials: {access_key_id: '${SET}', access_key_secret: '${UNSET}'}", ""},
		"not a credential":       {"credentials: {access_key_id: '${UNSET}'}, deployment_id: 'a${UNSET}'", "polaris.yaml:4: providers.bedrock.deployment_id names the environment variable UNSET, which is not set"},
	} {
		_, warnings, problems := loadText(t, "version: 3\nproviders:\n  bedrock:\n    {"+test.settings+", models: {use: ['amazon.nova-pro-v1:0']}}\n")
		if warnings != test.want || problems != "" {
			t.Errorf("%s: warnings = %q, want %q, problems = %s", name, warnings, test.want, problems)
		}
	}
}

func TestLoadDropsExpiredRuntimeAuthorities(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	expired, valid := now.Add(-time.Second).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)
	content := func(retainUntil string) string {
		return fmt.Sprintf(`version: 3
providers:
  replicate:
    deployment_id: active
    credentials: {api_key: k}
    runtime_authorities:
      - {deployment_id: old, retain_until: "%s", credentials: {api_key: o}, models: {use: [minimax/hailuo-02]}}
      - {deployment_id: older, retain_until: "%s", credentials: {api_key: p}, models: {use: [minimax/hailuo-02]}}
    models: {use: [minimax/hailuo-02]}
`, retainUntil, valid)
	}
	cfg, warnings, problems := loadText(t, content(expired))
	if problems != "" {
		t.Fatal(problems)
	}
	if left := cfg.Providers["replicate"].RuntimeAuthorities; len(left) != 1 || left[0].DeploymentID != "older" {
		t.Errorf("runtime_authorities = %v", left)
	}
	if want := "polaris.yaml:7: providers.replicate.runtime_authorities[0] expired at " + expired + " and is ignored; remove it"; warnings != want {
		t.Errorf("warnings = %s, want %s", warnings, want)
	}
	for _, retainUntil := range []string{"", "tomorrow", now.Add(-time.Hour).Format(time.RFC1123), now.Add(9 * 24 * time.Hour).Format(time.RFC3339)} {
		if _, _, problems := loadText(t, content(retainUntil)); !strings.Contains(problems, "polaris.yaml:7: providers.replicate.runtime_authorities[0].retain_until must be") {
			t.Errorf("retain_until %q: problems = %s", retainUntil, problems)
		}
	}
}

func TestLoadReportsUnknownModelReferences(t *testing.T) {
	const evaluation = `version: 3
runtime:
  cache: {response_cache: {enabled: true, semantic: {enabled: true, embedding_model: openai/embed, max_turns: 1}}}
  guardrails:
    enabled: true
    policies:
      - {name: a, phase: both, action: block, fail_mode: closed, match: {model: "*"}, detectors: {llm_judge: {model: openai/judge, timeout_ms: 5}}}
providers:
  openai:
    models:
      use: [gpt-6.2-sol, voice, speech]
      overrides:
        voice: {modality: audio, audio_pipeline: {chat_model: gpt-6-luna, stt_model: openai/whisperr, tts_model: speech}}
        speech: {modality: voice}
routing:
  fallbacks:
    - {from: openai/gpt-6.2-so, to: [openai/gpt-6.2-sol, chat/alias]}
  aliases: {chat/alias: openai/gpt-6.2-sol}
`
	_, warnings, problems := loadText(t, evaluation)
	if problems != "" {
		t.Fatal(problems)
	}
	want := []string{
		"polaris.yaml:3: runtime.cache.response_cache.semantic.embedding_model refers to openai/embed, which is not a configured model",
		"polaris.yaml:7: runtime.guardrails.policies[0].detectors.llm_judge.model refers to openai/judge, which is not a configured model",
		"polaris.yaml:13: providers.openai.models.overrides.voice.audio_pipeline.stt_model refers to openai/whisperr, which is not a configured model",
		"polaris.yaml:17: routing.fallbacks[0].from refers to openai/gpt-6.2-so, which is not a configured model; did you mean openai/gpt-6.2-sol?",
		"polaris.yaml:17: routing.fallbacks[0].to[1] refers to chat/alias, which is not a configured model",
	}
	for index, line := range strings.Split(warnings, "\n") {
		if index >= len(want) || !strings.HasPrefix(line, want[index]) {
			t.Errorf("warning %d = %s", index, line)
		}
	}

	_, warnings, problems = loadText(t, strings.Replace(evaluation, "runtime:\n", "runtime:\n  deployment: {profile: production}\n", 1))
	for _, line := range want[3:] {
		line = strings.Replace(line, "polaris.yaml:17", "polaris.yaml:18", 1)
		if !strings.Contains(problems, line) || strings.Contains(warnings, line) {
			t.Errorf("production does not reject: %s", line)
		}
	}
}
