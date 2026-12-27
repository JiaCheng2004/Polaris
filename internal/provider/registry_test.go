package provider

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/catalog"
)

func TestNewServesTheModelsOfEveryProvider(t *testing.T) {
	bedrock := config.ProviderConfig{AccessKeyID: "AKIAEXAMPLE", AccessKeySecret: "secret", Location: "us-east-1"}
	byteDance := config.ProviderConfig{
		APIKey: "ark", SpeechAPIKey: "speech", AppID: "app", SpeechAccessToken: "token",
	}
	pipeline := config.AudioPipelineConfig{ChatModel: "gpt-6-luna", STTModel: "whisper-1", TTSModel: "speech-model"}
	dialog := config.AudioRealtimeConfig{Transport: "bytedance_dialog", Auth: "access_token", Model: "1.2.1.1"}
	apiKey := config.ProviderConfig{APIKey: "key"}

	chat := func(r *Registry, id string) error { _, err := r.GetChatAdapter(id); return err }
	embed := func(r *Registry, id string) error { _, err := r.GetEmbedAdapter(id); return err }
	image := func(r *Registry, id string) error { _, err := r.GetImageAdapter(id); return err }
	video := func(r *Registry, id string) error { _, err := r.GetVideoAdapter(id); return err }
	voice := func(r *Registry, id string) error { _, err := r.GetVoiceAdapter(id); return err }
	live := func(r *Registry, id string) error { _, err := r.GetStreamingTranscriptionAdapter(id); return err }
	audio := func(r *Registry, id string) error { _, err := r.GetAudioAdapter(id); return err }
	accessors := []func(*Registry, string) error{chat, embed, image, video, voice, live, audio}

	for _, test := range []struct {
		provider   string
		connection config.ProviderConfig
		model      string
		settings   config.ModelConfig
		serves     int // index into accessors
	}{
		{"anthropic", apiKey, "claude-sonnet-4-6", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"bedrock", bedrock, "global.amazon.nova-2-lite-v1:0", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"bedrock", bedrock, "amazon.titan-embed-text-v2:0", config.ModelConfig{Modality: modality.ModalityEmbed}, 1},
		{"bytedance", byteDance, "doubao-pro-256k", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"bytedance", byteDance, "seedream-4.5", config.ModelConfig{Modality: modality.ModalityImage}, 2},
		{"bytedance", byteDance, "seedance-2.0", config.ModelConfig{Modality: modality.ModalityVideo}, 3},
		{"bytedance", byteDance, "doubao-tts-2.0", config.ModelConfig{Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilityTTS}}, 4},
		{"bytedance", byteDance, "doubao-asr-2.0", config.ModelConfig{Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilitySTT}}, 4},
		{"bytedance", byteDance, "doubao-streaming-asr-2.0", config.ModelConfig{Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilityStreaming}}, 5},
		{"bytedance", byteDance, "doubao-audio", config.ModelConfig{Modality: modality.ModalityAudio, RealtimeSession: dialog}, 6},
		{"deepseek", apiKey, "deepseek-chat", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"fireworks", apiKey, "accounts/fireworks/models/glm-5p3-flash", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"google", apiKey, "gemini-4-neon", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"google", apiKey, "gemini-embedding-001", config.ModelConfig{Modality: modality.ModalityEmbed}, 1},
		{"google", apiKey, "gemini-3-pro-image", config.ModelConfig{Modality: modality.ModalityImage}, 2},
		{"google-vertex", config.ProviderConfig{ProjectID: "project", Location: "us-central1"}, "veo-3.1-generate-001", config.ModelConfig{Modality: modality.ModalityVideo}, 3},
		{"groq", apiKey, "openai/gpt-oss-120b", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"mistral", apiKey, "mistral-small-2603", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"nvidia", apiKey, "nvidia/nemotron-3.5-super-vl-120b-a12b", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"nvidia", apiKey, "nvidia/nv-embedqa-e5-v5", config.ModelConfig{Modality: modality.ModalityEmbed}, 1},
		{"ollama", config.ProviderConfig{}, "gemma4", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"openai", apiKey, "gpt-6.2-sol", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"openai", apiKey, "text-embedding-3-small", config.ModelConfig{Modality: modality.ModalityEmbed}, 1},
		{"openai", apiKey, "gpt-image-2.6-flare", config.ModelConfig{Modality: modality.ModalityImage}, 2},
		{"openai", apiKey, "speech-model", config.ModelConfig{Modality: modality.ModalityVoice}, 4},
		{"openai", apiKey, "pipeline", config.ModelConfig{Modality: modality.ModalityAudio, AudioPipeline: pipeline}, 6},
		{"openrouter", apiKey, "openai/gpt-6-luna", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"qwen", apiKey, "qwen-max", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"qwen", apiKey, "qwen-image-2.0", config.ModelConfig{Modality: modality.ModalityImage}, 2},
		{"replicate", apiKey, "minimax/hailuo-02", config.ModelConfig{Modality: modality.ModalityVideo}, 3},
		{"together", apiKey, "zai-org/GLM-5.3-Flash", config.ModelConfig{Modality: modality.ModalityChat}, 0},
		{"xai", apiKey, "grok-4.7", config.ModelConfig{Modality: modality.ModalityChat}, 0},
	} {
		id := test.provider + "/" + test.model
		t.Run(id, func(t *testing.T) {
			settings := test.connection
			settings.PricingTier, settings.PricingDeployment = "batch", "eu"
			settings.Models = map[string]config.ModelConfig{test.model: test.settings}
			registry, warnings := newRegistry(t, map[string]config.ProviderConfig{test.provider: settings}, config.RoutingConfig{})
			if len(warnings) != 0 {
				t.Fatalf("warnings = %q, want none", warnings)
			}
			for index, get := range accessors {
				err := get(registry, id)
				if index == test.serves && err != nil {
					t.Errorf("accessor %d: %v", index, err)
				}
				if index != test.serves && !errors.Is(err, ErrAdapterMissing) {
					t.Errorf("accessor %d: error = %v, want ErrAdapterMissing", index, err)
				}
			}
			model := resolve(t, registry, id)
			if model.Name != test.model || model.Provider != test.provider || model.ConnectionDeploymentID != EvaluationConnectionDeploymentID ||
				model.PricingTier != "batch" || model.PricingDeployment != "eu" {
				t.Errorf("model = %+v", model)
			}
		})
	}
}

func TestNewReportsWhatItLeavesOut(t *testing.T) {
	chat := map[string]config.ModelConfig{"m": {Modality: modality.ModalityChat, Capabilities: []modality.Capability{modality.CapabilityStreaming}}}
	speech := func(capabilities ...modality.Capability) map[string]config.ModelConfig {
		return map[string]config.ModelConfig{"m": {Modality: modality.ModalityVoice, Capabilities: capabilities}}
	}
	audio := func(session config.AudioRealtimeConfig) map[string]config.ModelConfig {
		return map[string]config.ModelConfig{"m": {Modality: modality.ModalityAudio, RealtimeSession: session}}
	}
	openAI := map[string]config.ProviderConfig{"openai": {APIKey: "key", Models: chat}}

	tests := map[string]struct {
		providers map[string]config.ProviderConfig
		routing   config.RoutingConfig
		want      string
	}{
		"missing credentials": {
			providers: map[string]config.ProviderConfig{"xai": {Models: chat}, "openai": {Models: chat}, "ollama": {Models: chat}},
			want:      "providers without complete credentials are switched off: openai, xai",
		},
		"unknown provider": {
			providers: map[string]config.ProviderConfig{"unheard-of": {APIKey: "key", Models: chat}},
			want:      "provider unheard-of is configured but not supported by this runtime build",
		},
		"modality without an API": {
			providers: map[string]config.ProviderConfig{"xai": {APIKey: "key", Models: map[string]config.ModelConfig{"m": {Modality: modality.ModalityEmbed}}}},
			want:      "model xai/m is disabled because the provider has no API for modality embed",
		},
		"voice model without a voice capability": {
			providers: map[string]config.ProviderConfig{"bytedance": {SpeechAPIKey: "speech", Models: speech()}},
			want:      "model bytedance/m is disabled because the provider has no API for modality voice",
		},
		"OpenAI audio without a pipeline": {
			providers: map[string]config.ProviderConfig{"openai": {APIKey: "key", Models: audio(config.AudioRealtimeConfig{})}},
			want:      "model openai/m is disabled because a supported realtime_session transport or audio_pipeline.chat_model, stt_model, and tts_model are required",
		},
		"ByteDance chat": {
			providers: map[string]config.ProviderConfig{"bytedance": {SpeechAPIKey: "speech", Models: chat}},
			want:      "model bytedance/m is disabled because providers.bytedance.api_key is required for ByteDance models",
		},
		"ByteDance speech": {
			providers: map[string]config.ProviderConfig{"bytedance": {APIKey: "ark", Models: speech(modality.CapabilityTTS)}},
			want:      "model bytedance/m is disabled because providers.bytedance.speech_api_key is required for ByteDance speech",
		},
		"ByteDance streaming transcription": {
			providers: map[string]config.ProviderConfig{"bytedance": {APIKey: "ark", AppID: "app", Models: speech(modality.CapabilityStreaming)}},
			want:      "model bytedance/m is disabled because providers.bytedance.speech_access_token is required for ByteDance streaming transcription",
		},
		"ByteDance speech that also streams": {
			providers: map[string]config.ProviderConfig{"bytedance": {SpeechAPIKey: "speech", Models: speech(modality.CapabilitySTT, modality.CapabilityStreaming)}},
			want:      "model bytedance/m is disabled because providers.bytedance.app_id is required for ByteDance speech",
		},
		"ByteDance realtime audio": {
			providers: map[string]config.ProviderConfig{"bytedance": {APIKey: "ark", Models: audio(config.AudioRealtimeConfig{Transport: "bytedance_dialog"})}},
			want:      "model bytedance/m is disabled because providers.bytedance.app_id is required for ByteDance realtime audio sessions",
		},
		"ByteDance realtime audio with an API key": {
			providers: map[string]config.ProviderConfig{"bytedance": {APIKey: "ark", Models: audio(config.AudioRealtimeConfig{Transport: "bytedance_dialog", Auth: "api_key"})}},
			want:      "model bytedance/m is disabled because providers.bytedance.speech_api_key is required for ByteDance realtime audio sessions with realtime_session.auth=api_key",
		},
		"ByteDance cascaded audio": {
			providers: map[string]config.ProviderConfig{"bytedance": {APIKey: "ark", SpeechAPIKey: "speech", Models: audio(config.AudioRealtimeConfig{})}},
			want:      "model bytedance/m is disabled because providers.bytedance.app_id is required for ByteDance cascaded audio sessions",
		},
		"ByteDance audio without a pipeline": {
			providers: map[string]config.ProviderConfig{"bytedance": {APIKey: "ark", AppID: "app", SpeechAPIKey: "speech", Models: audio(config.AudioRealtimeConfig{})}},
			want:      "model bytedance/m is disabled because a valid audio_pipeline or realtime_session configuration is required",
		},
		"alias of an unavailable model": {
			providers: openAI,
			routing:   config.RoutingConfig{Aliases: map[string]string{"a": "openai/other"}},
			want:      "alias a points to unavailable model openai/other",
		},
		"alias named like a model": {
			providers: openAI,
			routing:   config.RoutingConfig{Aliases: map[string]string{"openai/m": "openai/m"}},
			want:      "alias openai/m conflicts with an existing model id and was skipped",
		},
		"selector that matches nothing": {
			providers: openAI,
			routing:   config.RoutingConfig{Selectors: map[string]config.RoutingSelector{"s": {Modality: modality.ModalityImage}}},
			want:      "selector s did not match any enabled model and was skipped",
		},
		"selector named like an alias": {
			providers: openAI,
			routing: config.RoutingConfig{
				Aliases:   map[string]string{"s": "openai/m"},
				Selectors: map[string]config.RoutingSelector{"s": {Modality: modality.ModalityChat}},
			},
			want: "selector s conflicts with an existing alias or model id and was skipped",
		},
		"preference that is not available": {
			providers: openAI,
			routing: config.RoutingConfig{Selectors: map[string]config.RoutingSelector{
				"s": {Modality: modality.ModalityChat, Prefer: []string{"openai/m", "openai/typo"}},
			}},
			want: "selector s prefers openai/typo, which is not available",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			_, warnings := newRegistry(t, test.providers, test.routing)
			if !slices.Equal(warnings, []string{test.want}) {
				t.Fatalf("warnings = %q, want %q", warnings, test.want)
			}
		})
	}
}

func TestNewRejectsSettingsItCannotHonor(t *testing.T) {
	const later = "2099-01-01T00:00:00Z"
	chat := map[string]config.ModelConfig{"m": {Modality: modality.ModalityChat}}
	retained := func(authorities ...config.ProviderRuntimeAuthorityConfig) config.ProviderConfig {
		return config.ProviderConfig{APIKey: "key", RuntimeAuthorities: authorities}
	}
	tests := map[string]struct {
		provider string
		settings config.ProviderConfig
		want     string
	}{
		"cleanup for a provider without files": {
			"xai", config.ProviderConfig{CleanupAuthorities: []config.ProviderCleanupAuthorityConfig{{DeploymentID: "old", APIKey: "old"}}},
			"configure provider xai: cleanup authority old: adapter missing",
		},
		"cleanup without the files host": {
			"qwen", config.ProviderConfig{APIKey: "key", CleanupAuthorities: []config.ProviderCleanupAuthorityConfig{{DeploymentID: "old", APIKey: "old"}}},
			"configure provider qwen: cleanup authority old: adapter missing",
		},
		"cleanup for an unknown provider": {
			"unheard-of", config.ProviderConfig{CleanupAuthorities: []config.ProviderCleanupAuthorityConfig{{DeploymentID: "old"}}},
			"cleanup authority old: the provider is not supported",
		},
		"unreadable credentials": {
			"google-vertex", config.ProviderConfig{ProjectID: "project", Location: "us-central1", CredentialsFile: "/does/not/exist"},
			"configure provider google-vertex: credential source",
		},
		"retained until nobody knows when": {
			"xai", retained(config.ProviderRuntimeAuthorityConfig{DeploymentID: "old", RetainUntil: "soon", APIKey: "old", Models: chat}),
			"runtime authority old: invalid retain_until",
		},
		"retained without credentials": {
			"xai", retained(config.ProviderRuntimeAuthorityConfig{DeploymentID: "old", RetainUntil: later, Models: chat}),
			"runtime authority old: credentials are incomplete",
		},
		"retained model that cannot be served": {
			"xai", retained(config.ProviderRuntimeAuthorityConfig{DeploymentID: "old", RetainUntil: later, APIKey: "old", Models: map[string]config.ModelConfig{"m": {Modality: modality.ModalityVideo}}}),
			"runtime authority old: model xai/m cannot be continued because the provider has no API for modality video",
		},
		"retained twice": {
			"xai", retained(
				config.ProviderRuntimeAuthorityConfig{DeploymentID: "old", RetainUntil: later, APIKey: "old", Models: chat},
				config.ProviderRuntimeAuthorityConfig{DeploymentID: "old", RetainUntil: later, APIKey: "older", Models: chat},
			),
			"runtime authority old: duplicate deployment id",
		},
		"retained with ambient credentials": {
			"google-vertex", config.ProviderConfig{
				ProjectID: "project", Location: "us-central1",
				RuntimeAuthorities: []config.ProviderRuntimeAuthorityConfig{{DeploymentID: "old", RetainUntil: later, ProjectID: "old", Location: "us-central1"}},
			},
			"runtime authority old: an explicit credential source is required",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Providers = map[string]config.ProviderConfig{test.provider: test.settings}
			if _, _, err := New(&cfg); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("New() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestEveryCatalogProviderHasAConnector(t *testing.T) {
	models, err := catalog.Default()
	if err != nil {
		t.Fatal(err)
	}
	table := connectors()
	for _, providerName := range models.Providers() {
		if table[providerName] == nil {
			t.Errorf("the catalog lists models of %s, which has no connector", providerName)
		}
	}
}

func TestConfiguredNeedsNoCredentials(t *testing.T) {
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"openai":     {Models: map[string]config.ModelConfig{"gpt-6.2-sol": {Modality: modality.ModalityChat}}},
			"unheard-of": {Models: map[string]config.ModelConfig{"m": {Modality: modality.ModalityImage}}},
		},
		Routing: config.RoutingConfig{
			Aliases:   map[string]string{"default-chat": "openai/gpt-6.2-sol", "typo": "openai/gpt-6.2-soll"},
			Selectors: map[string]config.RoutingSelector{"pictures": {Modality: modality.ModalityImage}},
		},
	}
	registry, warnings, err := Configured(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"alias typo points to unavailable model openai/gpt-6.2-soll"}; !slices.Equal(warnings, want) {
		t.Errorf("warnings = %q, want %q", warnings, want)
	}
	if id := resolve(t, registry, "default-chat").ID; id != "openai/gpt-6.2-sol" {
		t.Errorf("alias resolved to %s", id)
	}
	if id := resolve(t, registry, "pictures").ID; id != "unheard-of/m" {
		t.Errorf("selector resolved to %s", id)
	}
	if _, err := registry.Resolve("typo", "", nil); !errors.Is(err, ErrUnknownAlias) {
		t.Errorf("Resolve(typo) error = %v, want ErrUnknownAlias", err)
	}
	if _, err := registry.GetChatAdapter("openai/gpt-6.2-sol"); !errors.Is(err, ErrAdapterMissing) {
		t.Errorf("GetChatAdapter() error = %v, want ErrAdapterMissing", err)
	}
}

func TestSameConnections(t *testing.T) {
	build := func(providers map[string]config.ProviderConfig) *Registry {
		registry, _ := newRegistry(t, providers, config.RoutingConfig{})
		return registry
	}
	retained := func(deploymentID string, until time.Time) config.ProviderRuntimeAuthorityConfig {
		return config.ProviderRuntimeAuthorityConfig{DeploymentID: deploymentID, RetainUntil: until.UTC().Format(time.RFC3339), APIKey: "b"}
	}
	openai := func(deploymentID string, authorities ...config.ProviderRuntimeAuthorityConfig) map[string]config.ProviderConfig {
		return map[string]config.ProviderConfig{"openai": {
			DeploymentID: deploymentID, APIKey: "a", RuntimeAuthorities: authorities,
			Models: map[string]config.ModelConfig{"gpt-6.2-sol": {Modality: modality.ModalityChat}, "gpt-5.5": {Modality: modality.ModalityChat}},
		}}
	}
	future, past := time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	base := build(openai("primary"))
	if count := base.ProviderCount(); count != 1 {
		t.Errorf("ProviderCount() = %d, want 1", count)
	}
	for name, test := range map[string]struct {
		other *Registry
		same  bool
	}{
		"the same":               {build(openai("primary")), true},
		"another connection":     {build(openai("secondary")), false},
		"a retained connection":  {build(openai("primary", retained("old", future))), false},
		"an expired connection":  {build(openai("primary", retained("old", past))), true},
		"no provider":            {build(nil), false},
		"another provider":       {build(map[string]config.ProviderConfig{"qwen": {DeploymentID: "primary", APIKey: "a"}}), false},
		"a provider without key": {build(map[string]config.ProviderConfig{"openai": openai("primary")["openai"], "xai": {DeploymentID: "x"}}), true},
	} {
		if base.SameConnections(test.other) != test.same || test.other.SameConnections(base) != test.same {
			t.Errorf("%s: SameConnections() is not %t", name, test.same)
		}
	}
	if !build(openai("primary", retained("old", future))).SameConnections(build(openai("primary", retained("old", future)))) ||
		build(openai("primary", retained("old", future))).SameConnections(build(openai("primary", retained("older", future)))) {
		t.Error("retained connections are not compared")
	}
}

// newRegistry builds a registry from the default configuration with the given
// providers and routes.
func newRegistry(t *testing.T, providers map[string]config.ProviderConfig, routing config.RoutingConfig) (*Registry, []string) {
	t.Helper()
	cfg := config.Default()
	cfg.Providers, cfg.Routing = providers, routing
	registry, warnings, err := New(&cfg)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return registry, warnings
}

func resolve(t *testing.T, registry *Registry, name string) Model {
	t.Helper()
	resolution, err := registry.Resolve(name, "", nil)
	if err != nil {
		t.Fatalf("Resolve(%q) error = %v", name, err)
	}
	return resolution.Model
}
