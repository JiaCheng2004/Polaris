package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

func pricesFrom(t *testing.T, models string) *pricing.Catalog {
	t.Helper()
	path := filepath.Join(t.TempDir(), "prices.yaml")
	if err := os.WriteFile(path, []byte("version: 1\nmodels:\n"+models), 0o600); err != nil {
		t.Fatal(err)
	}
	prices, err := pricing.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return prices
}

func registryFor(t *testing.T, cfg *config.Config) *provider.Registry {
	t.Helper()
	registry, _, err := provider.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

// withModel returns a configuration with one model, openai/test-model.
func withModel(model config.ModelConfig) *config.Config {
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{
		"openai": {DeploymentID: "primary", APIKey: "credential", Models: map[string]config.ModelConfig{"test-model": model}},
	}
	return &cfg
}

func TestValidatePricesOfModels(t *testing.T) {
	chat := config.ModelConfig{Modality: modality.ModalityChat, MaxOutputTokens: 4096}
	image := config.ModelConfig{Modality: modality.ModalityImage, Capabilities: []modality.Capability{modality.CapabilityGeneration}}
	speech := config.ModelConfig{Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilityTTS}}
	transcription := config.ModelConfig{Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilitySTT}}
	realtime := config.ModelConfig{
		Modality: modality.ModalityAudio, MaxOutputTokens: 4096, SessionTTL: 10 * time.Minute,
		RealtimeSession: config.AudioRealtimeConfig{Transport: "openai_realtime"},
		Capabilities:    []modality.Capability{modality.CapabilityAudioInput, modality.CapabilityAudioOutput},
	}
	for name, test := range map[string]struct {
		model   config.ModelConfig
		rates   string
		problem string // empty if the prices suffice
	}{
		"chat":                       {chat, "input_per_mtok: 1, output_per_mtok: 2", ""},
		"free chat":                  {chat, "input_per_mtok: 0, output_per_mtok: 0", ""},
		"chat without output":        {chat, "input_per_mtok: 1", "model openai/test-model has no price for output tokens"},
		"chat without input":         {chat, "output_per_mtok: 1", "model openai/test-model has no price for input tokens"},
		"chat without a limit":       {config.ModelConfig{Modality: modality.ModalityChat}, "input_per_mtok: 1, output_per_mtok: 2", "model openai/test-model needs max_output_tokens"},
		"embeddings":                 {config.ModelConfig{Modality: modality.ModalityEmbed}, "input_per_mtok: 1", ""},
		"embeddings without input":   {config.ModelConfig{Modality: modality.ModalityEmbed}, "output_per_mtok: 1", "no price for input tokens"},
		"images by number":           {image, "output_per_image: 1", ""},
		"images by tokens":           {image, "output_image_token_per_mtok: 1", ""},
		"images by text tokens":      {image, "output_per_mtok: 1", "no price for images"},
		"speech":                     {speech, "input_per_character: 1", ""},
		"speech by tokens":           {speech, "input_per_mtok: 1", "no price for characters"},
		"transcription by seconds":   {transcription, "input_per_audio_second: 1", ""},
		"transcription by tokens":    {transcription, "input_audio_token_per_mtok: 1", ""},
		"transcription by text":      {transcription, "input_per_mtok: 1", "no price for input audio"},
		"realtime by tokens":         {realtime, "input_audio_token_per_mtok: 1, output_audio_token_per_mtok: 1", ""},
		"realtime by seconds":        {realtime, "input_per_audio_second: 1, output_per_audio_second: 1", ""},
		"realtime without an answer": {realtime, "input_per_audio_second: 1", "no price for output audio"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := withModel(test.model)
			registry := registryFor(t, cfg)
			if len(registry.ListModels(false)) != 1 {
				t.Fatal("the registry does not have the model")
			}
			prices := pricesFrom(t, "  openai/test-model: {pricing: {"+test.rates+"}}\n")
			if err := ValidatePrices(cfg, registry, prices); err != nil {
				t.Errorf("an evaluation gateway refused the prices: %v", err)
			}

			cfg.Deployment.Profile = config.DeploymentProduction
			err := ValidatePrices(cfg, registry, prices)
			if test.problem == "" && err != nil || test.problem != "" && (err == nil || !strings.Contains(err.Error(), test.problem)) {
				t.Errorf("error = %v, want %q", err, test.problem)
			}
		})
	}
}

func TestValidatePricesNamesEveryProblem(t *testing.T) {
	cfg := withModel(config.ModelConfig{
		Modality: modality.ModalityAudio, Capabilities: []modality.Capability{modality.CapabilityAudioOutput}, SessionTTL: time.Hour,
		RealtimeSession: config.AudioRealtimeConfig{Transport: "openai_realtime"},
	})
	cfg.Deployment.Profile = config.DeploymentProduction
	account := cfg.Providers["openai"]
	account.PricingTier, account.PricingDeployment = "flex", "us"
	cfg.Providers["openai"] = account
	registry := registryFor(t, cfg)

	err := ValidatePrices(cfg, registry, pricesFrom(t, "  openai/test-model: {pricing: {per_call: 1}}\n"))
	for _, want := range []string{
		`does not have the tier "flex" that provider openai is billed for`,
		`does not have the deployment "us" that provider openai is billed for`,
		"needs max_output_tokens",
		"no price for input audio",
		"no price for output audio",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want %q in it", err, want)
		}
	}
	if err := ValidatePrices(cfg, registry, pricesFrom(t, "  openai/another: {pricing: {per_call: 1}}\n")); err == nil || !strings.Contains(err.Error(), "openai/test-model is not in the price table") {
		t.Errorf("a missing model gives %v", err)
	}
	cfg.Providers = nil
	if err := ValidatePrices(cfg, registryFor(t, cfg), pricing.Default()); err == nil || !strings.Contains(err.Error(), "at least one enabled provider model") {
		t.Errorf("production without models gives %v", err)
	}
}

// Models that their manifests do not admit would only refuse every request.
func TestProductionNeedsManifestsForItsModels(t *testing.T) {
	cfg := withModel(config.ModelConfig{Modality: modality.ModalityChat, MaxOutputTokens: 4096})
	cfg.Manifests.Enabled, cfg.Manifests.Directory = true, "../../../config/provider-manifests"
	prices := pricesFrom(t, "  openai/test-model: {pricing: {input_per_mtok: 1, output_per_mtok: 2}}\n")
	if err := ValidatePrices(cfg, registryFor(t, cfg), prices); err != nil {
		t.Errorf("evaluation: %v", err)
	}
	cfg.Deployment.Profile = config.DeploymentProduction
	if err := ValidatePrices(cfg, registryFor(t, cfg), prices); err == nil || !strings.Contains(err.Error(), "the provider manifests do not cover all required operations: model openai/test-model") {
		t.Errorf("production: %v", err)
	}
	cfg.Manifests.AllowQuarantined, cfg.Manifests.AllowPreview = true, true
	if err := ValidatePrices(cfg, registryFor(t, cfg), prices); err != nil {
		t.Errorf("production that accepts them: %v", err)
	}
}

func TestValidatePricesAcceptsBillingSelectors(t *testing.T) {
	cfg := withModel(config.ModelConfig{Modality: modality.ModalityChat, MaxOutputTokens: 4096})
	account := cfg.Providers["openai"]
	account.PricingTier, account.PricingDeployment = "flex", "us"
	cfg.Providers["openai"] = account
	registry := registryFor(t, cfg)
	prices := pricesFrom(t, `  openai/test-model:
    pricing: {input_per_mtok: 1, output_per_mtok: 2}
    tiers: {flex: {multiplier: 0.5}}
    deployments: {us: {multiplier: 1.1}}
`)
	if err := ValidatePrices(cfg, registry, prices); err != nil {
		t.Error(err)
	}
	resolution, err := registry.Resolve("openai/test-model", modality.ModalityChat, nil)
	if err != nil {
		t.Fatal(err)
	}
	if model := resolution.Model; model.PricingTier != "flex" || model.PricingDeployment != "us" {
		t.Errorf("the model is billed for %q and %q", model.PricingTier, model.PricingDeployment)
	}
}

func TestHolderReplacesSnapshots(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.StaticKeys = []config.StaticKeyConfig{{Name: "one", KeyHash: "sha256:one"}}
	holder := NewHolder(&cfg, nil)
	first := holder.Current()
	if first.Pricing != pricing.Estimator(pricing.Default()) || first.StaticKeys["sha256:one"].Name != "one" {
		t.Fatalf("first snapshot = %+v", first)
	}

	prices := pricesFrom(t, "  own/model: {pricing: {per_call: 1}}\n")
	holder.SwapPricing(prices)
	second := holder.Current()
	if first.Pricing == pricing.Estimator(prices) || second.Pricing != pricing.Estimator(prices) || second.Config != &cfg || len(second.StaticKeys) != 1 {
		t.Fatalf("snapshots = %+v and %+v", first, second)
	}

	next := config.Default()
	holder.Swap(&next, nil)
	if third := holder.Current(); third.Config != &next || third.Pricing != pricing.Estimator(prices) || len(third.StaticKeys) != 0 {
		t.Fatalf("third snapshot = %+v", third)
	}
	if (*Holder)(nil).Current() != nil {
		t.Error("a missing holder has a snapshot")
	}
}
