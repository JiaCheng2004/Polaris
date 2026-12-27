package client

// RoutingOptions narrows or orders the models that a family name or a selector
// may stand for. They have no effect on a model that is named exactly.
type RoutingOptions struct {
	Providers           []string `json:"providers,omitempty"`
	ExcludeProviders    []string `json:"exclude_providers,omitempty"`
	Capabilities        []string `json:"capabilities,omitempty"`
	Statuses            []string `json:"statuses,omitempty"`             // ga, preview, experimental
	VerificationClasses []string `json:"verification_classes,omitempty"` // strict, opt_in, skipped
	// Prefer names models, aliases, or families, the best one first.
	Prefer      []string `json:"prefer,omitempty"`
	CostTier    string   `json:"cost_tier,omitempty"`    // low, balanced, premium
	LatencyTier string   `json:"latency_tier,omitempty"` // fast, balanced, best_quality
}
