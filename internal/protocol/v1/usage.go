package v1

import "encoding/json"

type UsageCompleteness string

const (
	UsageCompletenessComplete UsageCompleteness = "complete"
	UsageCompletenessPartial  UsageCompleteness = "partial"
	UsageCompletenessUnknown  UsageCompleteness = "unknown"
)

type UsageSource string

const (
	UsageSourceProviderReported UsageSource = "provider_reported"
	UsageSourceMeasured         UsageSource = "measured"
	UsageSourceEstimated        UsageSource = "estimated"
)

type UsageUnit string

const (
	UsageUnitToken     UsageUnit = "token"
	UsageUnitSecond    UsageUnit = "second"
	UsageUnitImage     UsageUnit = "image"
	UsageUnitPixel     UsageUnit = "pixel"
	UsageUnitByte      UsageUnit = "byte"
	UsageUnitByteHour  UsageUnit = "byte_hour"
	UsageUnitCall      UsageUnit = "call"
	UsageUnitRequest   UsageUnit = "request"
	UsageUnitCharacter UsageUnit = "character"
)

const (
	UsageDimensionInputTextTokens    = "tokens.input.text"
	UsageDimensionOutputTextTokens   = "tokens.output.text"
	UsageDimensionCacheReadTokens    = "tokens.cache.read"
	UsageDimensionCacheWriteTokens   = "tokens.cache.write"
	UsageDimensionReasoningTokens    = "tokens.reasoning"
	UsageDimensionInputAudioTokens   = "tokens.audio.input"
	UsageDimensionOutputAudioTokens  = "tokens.audio.output"
	UsageDimensionInputAudioSeconds  = "seconds.audio.input"
	UsageDimensionOutputAudioSeconds = "seconds.audio.output"
	UsageDimensionInputImages        = "images.input"
	UsageDimensionOutputImages       = "images.output"
	UsageDimensionInputPixels        = "pixels.input"
	UsageDimensionOutputPixels       = "pixels.output"
	UsageDimensionInputVideoSeconds  = "seconds.video.input"
	UsageDimensionOutputVideoSeconds = "seconds.video.output"
	UsageDimensionToolCalls          = "tool.calls"
	UsageDimensionMCPCalls           = "mcp.calls"
	UsageDimensionStorageByteHours   = "storage.byte_hours"
	UsageDimensionRequests           = "requests"
)

type UsageRecord struct {
	Dimension   string      `json:"dimension"`
	Quantity    string      `json:"quantity"`
	Unit        UsageUnit   `json:"unit"`
	Scope       string      `json:"scope,omitempty"`
	Billable    bool        `json:"billable"`
	Source      UsageSource `json:"source"`
	Provider    string      `json:"provider,omitempty"`
	Model       string      `json:"model,omitempty"`
	ServiceTier string      `json:"service_tier,omitempty"`
}

type UsageReport struct {
	Records      []UsageRecord     `json:"records,omitempty"`
	Completeness UsageCompleteness `json:"completeness"`
	Missing      []string          `json:"missing,omitempty"`
	ProviderRaw  json.RawMessage   `json:"provider_raw,omitempty"`
}

type CostCompleteness string

const (
	CostCompletenessComplete CostCompleteness = "complete"
	CostCompletenessPartial  CostCompleteness = "partial"
	CostCompletenessUnknown  CostCompleteness = "unknown"
)

type CostLineItem struct {
	Dimension  string `json:"dimension"`
	Quantity   string `json:"quantity"`
	Unit       string `json:"unit"`
	Rate       string `json:"rate"`
	RateUnit   string `json:"rate_unit"`
	Amount     string `json:"amount"`
	RateCardID string `json:"rate_card_id"`
}

type CostReport struct {
	Currency     string           `json:"currency"`
	Total        string           `json:"total,omitempty"`
	Completeness CostCompleteness `json:"completeness"`
	Missing      []string         `json:"missing,omitempty"`
	RateCardID   string           `json:"rate_card_id,omitempty"`
	LineItems    []CostLineItem   `json:"line_items,omitempty"`
}
