package modality

import (
	"cmp"
	"slices"
	"strings"
)

// ReasoningOptions say how much a model may think before it answers. Options without
// a value ask it to think and leave the amount to the model.
type ReasoningOptions struct {
	Effort       string `json:"effort,omitempty"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
	// Disabled switches reasoning off, like the effort [NoReasoning]. Another effort
	// next to it only says how much work the answer is worth.
	Disabled bool `json:"disabled,omitempty"`
}

// NoReasoning is the effort of a model that must not think. Many models think unless
// they are told not to, and some cannot be stopped.
const NoReasoning = "none"

// ReasoningBudgetTokens returns the thinking budget for models that take a token
// count instead of an effort level, or zero when the options ask for neither.
func ReasoningBudgetTokens(options *ReasoningOptions) int {
	if options != nil && options.BudgetTokens > 0 {
		return options.BudgetTokens
	}
	switch ReasoningEffort(options) {
	case "minimal":
		return 1024
	case "low":
		return 2048
	case "medium":
		return 4096
	case "high":
		return 8192
	case "xhigh":
		return 16384
	case "max":
		return 32768
	default:
		return 0
	}
}

// efforts holds the levels in ascending order.
var efforts = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// ReasoningEffort returns the normalized effort level, NoReasoning, or the empty
// string when the options leave it to the model.
func ReasoningEffort(options *ReasoningOptions) string {
	if options == nil {
		return ""
	}
	effort := strings.ToLower(strings.TrimSpace(options.Effort))
	switch {
	case options.Disabled || effort == NoReasoning:
		return NoReasoning
	case slices.Contains(efforts, effort):
		return effort
	default:
		return ""
	}
}

// NearestEffort translates a level for a model that knows only some of them. It
// returns the strongest known level that is not above effort, or else the weakest.
// The known levels must be in ascending order. An empty effort stays empty.
// NoReasoning stays as it is, and no other effort becomes NoReasoning, because no
// level means the same.
func NearestEffort(effort string, known []string) string {
	wanted := slices.Index(efforts, effort)
	if wanted < 0 {
		return effort
	}
	nearest := ""
	for _, level := range known {
		if level != NoReasoning && (nearest == "" || slices.Index(efforts, level) <= wanted) {
			nearest = level
		}
	}
	return cmp.Or(nearest, effort)
}
