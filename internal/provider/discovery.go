package provider

import (
	"cmp"
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// discovery is what clients can learn about the registry. It is prepared once,
// because it changes only with the registry.
type discovery struct {
	models  []Model // by canonical ID
	names   []Model // the same models, and an entry for each other name
	routing ModelRoutingMetadata
}

type ModelRoutingMetadata struct {
	Aliases   []ModelRoutingAlias             `json:"aliases,omitempty"`
	Selectors []ModelRoutingSelector          `json:"selectors,omitempty"`
	Defaults  map[string]ModelExecutorDefault `json:"defaults,omitempty"`
}

type ModelRoutingAlias struct {
	Alias      string `json:"alias"`
	Target     string `json:"target"`
	ResolvesTo string `json:"resolves_to"`
	Kind       string `json:"kind"`
}

type ModelRoutingSelector struct {
	Alias               string                `json:"alias"`
	ResolvesTo          string                `json:"resolves_to,omitempty"`
	Modality            modality.Modality     `json:"modality,omitempty"`
	Capabilities        []modality.Capability `json:"capabilities,omitempty"`
	Providers           []string              `json:"providers,omitempty"`
	ExcludeProviders    []string              `json:"exclude_providers,omitempty"`
	Statuses            []string              `json:"statuses,omitempty"`
	VerificationClasses []string              `json:"verification_classes,omitempty"`
	Prefer              []string              `json:"prefer,omitempty"`
	CostTier            string                `json:"cost_tier,omitempty"`
	LatencyTier         string                `json:"latency_tier,omitempty"`
}

type ModelExecutorDefault struct {
	Alias        string                `json:"alias"`
	Model        string                `json:"model"`
	Provider     string                `json:"provider,omitempty"`
	Modality     modality.Modality     `json:"modality,omitempty"`
	Capabilities []modality.Capability `json:"capabilities,omitempty"`
}

// ListModels returns the enabled models by ID. With includeAliases it also has
// an entry for every other name under which a model can be requested. The list
// is never nil. The caller may change its entries, but not the slices in them.
func (r *Registry) ListModels(includeAliases bool) []Model {
	if includeAliases {
		return slices.Clone(r.discovery.names)
	}
	return slices.Clone(r.discovery.models)
}

// RoutingMetadata describes the configured routes. The caller must not change it.
func (r *Registry) RoutingMetadata() ModelRoutingMetadata {
	return r.discovery.routing
}

func (r *Registry) discover(routing config.RoutingConfig) discovery {
	models := make([]Model, 0, len(r.models))
	for _, model := range inOrder(r.models) {
		models = append(models, *model)
	}
	names := slices.Clone(models)
	for name, found := range r.routes {
		names = append(names, r.choose(found.models, found.policy).listedAs(name, found.kind))
	}
	slices.SortFunc(names, func(a, b Model) int { return cmp.Compare(a.ID, b.ID) })
	return discovery{models: models, names: names, routing: r.describeRoutes(routing)}
}

func (r *Registry) describeRoutes(routing config.RoutingConfig) ModelRoutingMetadata {
	var metadata ModelRoutingMetadata
	for alias, target := range inOrder(routing.Aliases) {
		if r.routes[alias].kind == routeAlias {
			metadata.Aliases = append(metadata.Aliases, ModelRoutingAlias{
				Alias: alias, Target: target, ResolvesTo: target, Kind: routeAlias,
			})
		}
	}
	for name, selector := range inOrder(routing.Selectors) {
		found := r.routes[name]
		if found.kind != routeSelector {
			continue
		}
		metadata.Selectors = append(metadata.Selectors, ModelRoutingSelector{
			Alias:               name,
			ResolvesTo:          r.choose(found.models, found.policy).ID,
			Modality:            selector.Modality,
			Capabilities:        selector.Capabilities,
			Providers:           selector.Providers,
			ExcludeProviders:    selector.ExcludeProviders,
			Statuses:            selector.Statuses,
			VerificationClasses: selector.VerificationClasses,
			Prefer:              selector.Prefer,
			CostTier:            selector.CostTier,
			LatencyTier:         selector.LatencyTier,
		})
	}
	metadata.Defaults = r.defaults()
	return metadata
}

// defaults describes the names that clients use when they have no preference,
// by the task that each is for.
func (r *Registry) defaults() map[string]ModelExecutorDefault {
	found := map[string]ModelExecutorDefault{}
	for _, conventional := range []struct{ task, name string }{
		{"chat", "default-chat"},
		{"image_generation", "default-image"},
		{"video_generation", "default-video"},
		{"tts", "default-speech"},
		{"stt", "default-transcription"},
		{"streaming_transcription", "default-live-transcription"},
		{"audio", "default-realtime"},
		{"embedding", "default-embed"},
	} {
		resolution, err := r.Resolve(conventional.name, "", nil)
		if err != nil {
			continue
		}
		model := resolution.Model
		entry := ModelExecutorDefault{
			Alias:        conventional.name,
			Model:        model.ID,
			Provider:     model.Provider,
			Modality:     model.Modality,
			Capabilities: model.Capabilities,
		}
		found[conventional.task] = entry
		if conventional.task == "image_generation" && model.CapabilityFlags.ImageEdit {
			found["image_edit"] = entry
		}
	}
	return found
}
