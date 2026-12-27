package client

import (
	"context"
	"net/http"
	"net/url"
)

// ModelList has the models of the gateway, and other names for them if the
// request asked for these.
type ModelList struct {
	Object  string                `json:"object"`
	Data    []Model               `json:"data"`
	Routing *ModelRoutingMetadata `json:"routing,omitempty"`
}

// Model is a model or another name for one. A member that is empty is not
// known, or does not apply to models of this kind.
type Model struct {
	ID                string                `json:"id"`
	Object            string                `json:"object"`
	Kind              string                `json:"kind,omitempty"` // provider_variant, alias, selector, family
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
	Modality          string                `json:"modality"`
	Capabilities      []string              `json:"capabilities,omitempty"`
	Aliases           []string              `json:"aliases,omitempty"`
	CapabilityFlags   ModelCapabilityFlags  `json:"capability_flags"`
	Lifecycle         ModelLifecycle        `json:"lifecycle"`
	HostedTools       []ModelHostedTool     `json:"hosted_tools,omitempty"`
	Billing           *ModelBillingMetadata `json:"billing,omitempty"`
	Quota             *ModelQuotaMetadata   `json:"quota,omitempty"`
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
	SessionTTL        int64                 `json:"session_ttl,omitempty"` // in seconds
	ResolvesTo        string                `json:"resolves_to,omitempty"` // the model behind another name
}

// ModelCapabilityFlags has the main abilities of a model as yes or no.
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

// ModelLifecycle is the state of a model.
type ModelLifecycle struct {
	Enabled           bool   `json:"enabled"`
	Status            string `json:"status,omitempty"`
	Stability         string `json:"stability,omitempty"`
	VerificationClass string `json:"verification_class,omitempty"`
}

// ModelHostedTool is a tool that the provider runs for the model.
type ModelHostedTool struct {
	Name               string `json:"name"`
	Capability         string `json:"capability"`
	ResolvedServerSide bool   `json:"resolved_server_side"`
}

// ModelBillingMetadata says what a model costs. The rates are in dollars. A rate
// of 0 means free, and one that is absent is not known.
type ModelBillingMetadata struct {
	BillingMode    string             `json:"billing_mode,omitempty"`
	Unit           string             `json:"unit,omitempty"` // what is mainly paid for, such as token or image
	Currency       string             `json:"currency,omitempty"`
	Source         string             `json:"source,omitempty"` // where the provider publishes the prices
	EffectiveFrom  string             `json:"effective_from,omitempty"`
	EffectiveUntil string             `json:"effective_until,omitempty"`
	Notes          string             `json:"notes,omitempty"`
	Rates          map[string]float64 `json:"rates,omitempty"`
	// TieredRates replace Rates by the length of the prompt.
	TieredRates []ModelTieredRate `json:"tiered_rates,omitempty"`
	// These rates replace the general ones for a video resolution, a service tier,
	// or a deployment. A "multiplier" applies to all rates.
	Resolutions map[string]map[string]float64 `json:"resolutions,omitempty"`
	Tiers       map[string]map[string]float64 `json:"tiers,omitempty"`
	Deployments map[string]map[string]float64 `json:"deployments,omitempty"`
	// AdditionalUnits is what services cost that the gateway does not offer.
	AdditionalUnits map[string]float64 `json:"additional_units,omitempty"`
}

// ModelTieredRate has the rates for prompts with more tokens than the first number
// of Range and at most as many as the second, where 0 stands for no limit.
type ModelTieredRate struct {
	ID    string             `json:"id,omitempty"`
	Range [2]int             `json:"range"`
	Rates map[string]float64 `json:"rates,omitempty"`
}

// ModelQuotaMetadata says how much of a model the provider lets an account use.
// Models with the same QuotaBucket share their limits.
type ModelQuotaMetadata struct {
	QuotaBucket      string   `json:"quota_bucket,omitempty"`
	Unit             string   `json:"unit,omitempty"`
	DailyLimit       *float64 `json:"daily_limit,omitempty"`
	ConcurrencyLimit *int     `json:"concurrency_limit,omitempty"`
}

// ModelRoutingMetadata has the names that the operator gave to models. Defaults
// has the model behind each conventional name, such as "default-chat", by the
// task.
type ModelRoutingMetadata struct {
	Aliases   []ModelRoutingAlias             `json:"aliases,omitempty"`
	Selectors []ModelRoutingSelector          `json:"selectors,omitempty"`
	Defaults  map[string]ModelExecutorDefault `json:"defaults,omitempty"`
}

// ModelRoutingAlias is another name for one model.
type ModelRoutingAlias struct {
	Alias      string `json:"alias"`
	Target     string `json:"target"`
	ResolvesTo string `json:"resolves_to"`
	Kind       string `json:"kind"`
}

// ModelRoutingSelector is a name for the best model that meets conditions.
type ModelRoutingSelector struct {
	Alias               string   `json:"alias"`
	ResolvesTo          string   `json:"resolves_to,omitempty"`
	Modality            string   `json:"modality,omitempty"`
	Capabilities        []string `json:"capabilities,omitempty"`
	Providers           []string `json:"providers,omitempty"`
	ExcludeProviders    []string `json:"exclude_providers,omitempty"`
	Statuses            []string `json:"statuses,omitempty"`
	VerificationClasses []string `json:"verification_classes,omitempty"`
	Prefer              []string `json:"prefer,omitempty"`
	CostTier            string   `json:"cost_tier,omitempty"`
	LatencyTier         string   `json:"latency_tier,omitempty"`
}

// ModelExecutorDefault is the model behind a conventional name.
type ModelExecutorDefault struct {
	Alias        string   `json:"alias"`
	Model        string   `json:"model"`
	Provider     string   `json:"provider,omitempty"`
	Modality     string   `json:"modality,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// ListModels lists models.
func (c *Client) ListModels(ctx context.Context, includeAliases bool) (*ModelList, error) {
	query := url.Values{}
	if includeAliases {
		query.Set("include_aliases", "true")
	}

	var response ModelList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/models", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListModelCapabilities lists model capabilities.
func (c *Client) ListModelCapabilities(ctx context.Context, includeAliases bool) (*ModelList, error) {
	query := url.Values{}
	if includeAliases {
		query.Set("include_aliases", "true")
	}

	var response ModelList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/model-capabilities", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}
