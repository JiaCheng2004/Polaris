package runtime

import (
	"errors"
	"fmt"
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

// ValidatePrices checks that the enabled models can be billed: the price table has
// the tier and the deployment that a provider is billed for, and in production a
// rate for whatever a model is used for, so that a hard budget can bound and charge
// every request. The error names every problem.
func ValidatePrices(cfg *config.Config, registry *provider.Registry, prices pricing.Estimator) error {
	production := cfg.Deployment.Profile == config.DeploymentProduction
	models := registry.ListModels(false)
	var problems []error
	if production && len(models) == 0 {
		problems = append(problems, errors.New("production requires at least one enabled provider model"))
	}
	for _, model := range models {
		entry, priced := prices.Lookup(model.ID)
		if _, listed := entry.Tiers[model.PricingTier]; model.PricingTier != "" && !listed {
			problems = append(problems, fmt.Errorf("model %s: the price table does not have the tier %q that provider %s is billed for", model.ID, model.PricingTier, model.Provider))
		}
		if _, listed := entry.Deployments[model.PricingDeployment]; model.PricingDeployment != "" && !listed {
			problems = append(problems, fmt.Errorf("model %s: the price table does not have the deployment %q that provider %s is billed for", model.ID, model.PricingDeployment, model.Provider))
		}
		switch {
		case !production:
		case !priced:
			problems = append(problems, fmt.Errorf("model %s is not in the price table", model.ID))
		default:
			problems = append(problems, validateProductionModel(model, prices)...)
		}
	}
	if production {
		if err := registry.ValidateRequiredOperations(); err != nil {
			problems = append(problems, fmt.Errorf("the provider manifests do not cover all required operations: %w", err))
		}
	}
	return errors.Join(problems...)
}

func validateProductionModel(model provider.Model, prices pricing.Estimator) []error {
	var problems []error
	generates := model.Modality == modality.ModalityChat || model.Modality == modality.ModalityAudio
	if generates && model.MaxOutputTokens <= 0 {
		problems = append(problems, fmt.Errorf("model %s needs max_output_tokens, without which the cost of an answer has no limit", model.ID))
	}
	for _, use := range uses(model) {
		if !slices.ContainsFunc(use.measures, func(estimate pricing.EstimateRequest) bool {
			estimate.Model, estimate.Tier, estimate.Deployment = model.ID, model.PricingTier, model.PricingDeployment
			return prices.Estimate(estimate).Source == pricing.SourceTable
		}) {
			problems = append(problems, fmt.Errorf("model %s has no price for %s", model.ID, use.name))
		}
	}
	return problems
}

// use is something that a model is used for, and the ways in which a provider can
// charge for it. The price table needs a rate for one of them.
type use struct {
	name     string
	measures []pricing.EstimateRequest
}

func uses(model provider.Model) []use {
	inputTokens := use{"input tokens", []pricing.EstimateRequest{{InputTokens: 1}}}
	inputAudio := use{"input audio", []pricing.EstimateRequest{{InputAudioTokens: 1}, {AudioSeconds: 1}}}
	switch model.Modality {
	case modality.ModalityChat:
		return []use{inputTokens, {"output tokens", []pricing.EstimateRequest{{OutputTokens: 1}}}}
	case modality.ModalityEmbed:
		return []use{inputTokens}
	case modality.ModalityImage:
		return []use{{"images", []pricing.EstimateRequest{{OutputImageTokens: 1}, {Images: 1}}}}
	case modality.ModalityVideo:
		return []use{{"video", []pricing.EstimateRequest{{VideoSeconds: 1}}}}
	case modality.ModalityVoice:
		var voice []use
		if slices.Contains(model.Capabilities, modality.CapabilityTTS) {
			voice = append(voice, use{"characters", []pricing.EstimateRequest{{Characters: 1}}})
		}
		if slices.Contains(model.Capabilities, modality.CapabilitySTT) {
			voice = append(voice, inputAudio)
		}
		return voice
	case modality.ModalityAudio:
		audio := []use{inputAudio}
		if slices.Contains(model.Capabilities, modality.CapabilityAudioOutput) {
			audio = append(audio, use{"output audio", []pricing.EstimateRequest{{OutputAudioTokens: 1}, {OutputAudioSeconds: 1}}})
		}
		return audio
	default:
		return nil
	}
}
