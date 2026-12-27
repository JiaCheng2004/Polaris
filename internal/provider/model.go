package provider

import (
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/catalog"
)

// Model describes one model as the discovery API lists it. The members that are
// not encoded belong to the connection that serves the model.
type Model struct {
	ID                string                `json:"id"`
	Object            string                `json:"object"`
	Kind              string                `json:"kind,omitempty"`
	Provider          string                `json:"provider,omitempty"`
	ProviderVariant   string                `json:"provider_variant,omitempty"`
	DisplayName       string                `json:"display_name,omitempty"`
	FamilyID          string                `json:"family_id,omitempty"`
	FamilyDisplayName string                `json:"family_display_name,omitempty"`
	Status            string                `json:"status,omitempty"`
	VerificationClass string                `json:"verification_class,omitempty"`
	CostTier          string                `json:"cost_tier,omitempty"`
	LatencyTier       string                `json:"latency_tier,omitempty"`
	DocURL            string                `json:"doc_url,omitempty"`
	LastVerified      string                `json:"last_verified,omitempty"`
	Modality          modality.Modality     `json:"modality"`
	Capabilities      []modality.Capability `json:"capabilities,omitempty"`
	Aliases           []string              `json:"aliases,omitempty"`
	CapabilityFlags   ModelCapabilityFlags  `json:"capability_flags"`
	Lifecycle         ModelLifecycle        `json:"lifecycle"`
	HostedTools       []ModelHostedTool     `json:"hosted_tools,omitempty"`
	ContextWindow     int                   `json:"context_window,omitempty"`
	MaxOutputTokens   int                   `json:"max_output_tokens,omitempty"`
	MaxDuration       int                   `json:"max_duration,omitempty"`
	AllowedDurations  []int                 `json:"allowed_durations,omitempty"`
	AspectRatios      []string              `json:"aspect_ratios,omitempty"`
	Resolutions       []string              `json:"resolutions,omitempty"`
	Cancelable        bool                  `json:"cancelable,omitempty"`
	Voices            []string              `json:"voices,omitempty"`
	Formats           []string              `json:"formats,omitempty"`
	OutputFormats     []string              `json:"output_formats,omitempty"`
	MinDurationMs     int                   `json:"min_duration_ms,omitempty"`
	MaxDurationMs     int                   `json:"max_duration_ms,omitempty"`
	SampleRatesHz     []int                 `json:"sample_rates_hz,omitempty"`
	Dimensions        int                   `json:"dimensions,omitempty"`
	SessionTTL        int64                 `json:"session_ttl,omitempty"`
	ResolvesTo        string                `json:"resolves_to,omitempty"`

	Name                   string `json:"-"` // the ID without the provider
	FamilyPriority         int    `json:"-"`
	ConnectionDeploymentID string `json:"-"`
	PricingTier            string `json:"-"`
	PricingDeployment      string `json:"-"`
}

type ModelCapabilityFlags struct {
	Chat            bool `json:"chat"`
	Vision          bool `json:"vision"`
	FileInput       bool `json:"file_input"`
	ImageGeneration bool `json:"image_generation"`
	ImageEdit       bool `json:"image_edit"`
	VideoGeneration bool `json:"video_generation"`
	ToolCalling     bool `json:"tool_calling"`
	Streaming       bool `json:"streaming"`
}

type ModelLifecycle struct {
	Enabled           bool   `json:"enabled"`
	Status            string `json:"status,omitempty"`
	Stability         string `json:"stability,omitempty"`
	VerificationClass string `json:"verification_class,omitempty"`
}

type ModelHostedTool struct {
	Name               string `json:"name"`
	Capability         string `json:"capability"`
	ResolvedServerSide bool   `json:"resolved_server_side"`
}

// newModel combines the configuration of a model with what the catalog knows
// about it. A model that the catalog does not list has no descriptive metadata.
func newModel(models *catalog.Catalog, providerName, name string, cfg config.ModelConfig) *Model {
	id := providerName + "/" + name
	entry, _ := models.Lookup(id)
	return &Model{
		ID:                id,
		Object:            "model",
		Kind:              "provider_variant",
		Provider:          providerName,
		ProviderVariant:   id,
		Name:              name,
		DisplayName:       entry.DisplayName,
		FamilyID:          entry.FamilyID,
		FamilyDisplayName: entry.FamilyDisplayName,
		FamilyPriority:    entry.FamilyPriority,
		Status:            entry.Status,
		VerificationClass: entry.VerificationClass,
		CostTier:          entry.CostTier,
		LatencyTier:       entry.LatencyTier,
		DocURL:            entry.DocURL,
		LastVerified:      entry.LastVerified,
		Modality:          cfg.Modality,
		Capabilities:      slices.Clone(cfg.Capabilities),
		ContextWindow:     cfg.ContextWindow,
		MaxOutputTokens:   cfg.MaxOutputTokens,
		MaxDuration:       cfg.MaxDuration,
		AllowedDurations:  slices.Clone(cfg.AllowedDurations),
		AspectRatios:      slices.Clone(cfg.AspectRatios),
		Resolutions:       slices.Clone(cfg.Resolutions),
		Cancelable:        cfg.Cancelable,
		Voices:            slices.Clone(cfg.Voices),
		Formats:           slices.Clone(cfg.Formats),
		OutputFormats:     slices.Clone(cfg.OutputFormats),
		MinDurationMs:     cfg.MinDurationMs,
		MaxDurationMs:     cfg.MaxDurationMs,
		SampleRatesHz:     slices.Clone(cfg.SampleRatesHz),
		Dimensions:        cfg.Dimensions,
		SessionTTL:        int64(cfg.SessionTTL.Seconds()),
		CapabilityFlags:   capabilityFlags(cfg.Modality, cfg.Capabilities),
		HostedTools:       hostedTools(cfg.Capabilities),
		Lifecycle: ModelLifecycle{
			Enabled:           true,
			Status:            entry.Status,
			Stability:         stability(entry.Status),
			VerificationClass: entry.VerificationClass,
		},
	}
}

// listedAs returns the entry under which discovery lists another name of the model.
func (m Model) listedAs(name, kind string) Model {
	m.ResolvesTo = m.ID
	m.ID, m.Kind, m.Aliases = name, kind, nil
	return m
}

func capabilityFlags(kind modality.Modality, capabilities []modality.Capability) ModelCapabilityFlags {
	has := func(wanted ...modality.Capability) bool {
		return slices.ContainsFunc(wanted, func(capability modality.Capability) bool {
			return slices.Contains(capabilities, capability)
		})
	}
	return ModelCapabilityFlags{
		Chat:   kind == modality.ModalityChat,
		Vision: has(modality.CapabilityVision),
		FileInput: has(modality.CapabilityPDFInput, modality.CapabilityDocumentInput,
			modality.CapabilityFileReference),
		ImageGeneration: kind == modality.ModalityImage && has(modality.CapabilityGeneration),
		ImageEdit:       kind == modality.ModalityImage && has(modality.CapabilityEditing),
		VideoGeneration: kind == modality.ModalityVideo && has(modality.CapabilityTextToVideo,
			modality.CapabilityImageToVideo, modality.CapabilityGeneration),
		ToolCalling: has(modality.CapabilityFunctionCalling),
		Streaming:   has(modality.CapabilityStreaming),
	}
}

func stability(status string) string {
	switch status {
	case "ga":
		return "stable"
	case "experimental", "preview":
		return "experimental"
	default:
		return "unknown"
	}
}

func hostedTools(capabilities []modality.Capability) []ModelHostedTool {
	var tools []ModelHostedTool
	for _, tool := range []struct {
		capability modality.Capability
		name       string
	}{
		{modality.CapabilityHostedToolWebSearch, "web_search"},
		{modality.CapabilityHostedToolCodeInterpreter, "code_interpreter"},
		{modality.CapabilityHostedToolComputerUse, "computer_use"},
		{modality.CapabilityHostedToolURLContext, "url_context"},
	} {
		if slices.Contains(capabilities, tool.capability) {
			tools = append(tools, ModelHostedTool{Name: tool.name, Capability: string(tool.capability), ResolvedServerSide: true})
		}
	}
	return tools
}
