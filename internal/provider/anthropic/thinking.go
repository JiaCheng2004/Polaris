package anthropic

import (
	"cmp"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// minThinkingBudget is the smallest budget the API accepts.
const minThinkingBudget = 1024

var (
	// budgetModels think only against a fixed token budget. The list is closed:
	// every later model decides for itself how much to think, steered by effort.
	budgetModels = []string{"claude-opus-4-5", "claude-haiku-4-5"}
	// transitionalModels accept a budget as well as adaptive thinking.
	transitionalModels = []string{"claude-opus-4-6", "claude-sonnet-4-6", "claude-mythos-preview"}
)

type thinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

// setReasoning maps provider-neutral reasoning options onto the controls that
// the model has. The model, limits, and tools must be set before.
func (r *messagesRequest) setReasoning(options *modality.ReasoningOptions) error {
	if options == nil {
		return nil
	}
	effort := reasoningEffort(options)
	onlyBudget := matchesModel(r.Model, budgetModels)
	if modality.ReasoningEffort(options) == modality.NoReasoning {
		r.Thinking = &thinking{Type: "disabled"} // the API refuses it for models that always think
		if effort != "" && !onlyBudget {
			r.outputConfig().Effort = effort
		}
		return nil
	}
	if options.BudgetTokens > 0 {
		if !onlyBudget && !matchesModel(r.Model, transitionalModels) {
			return apierror.InvalidRequest("manual_thinking_not_supported", "reasoning.budget_tokens", "This Anthropic model does not accept manual thinking budgets; use reasoning.effort instead.")
		}
		if options.BudgetTokens >= r.MaxTokens {
			return apierror.InvalidRequest("invalid_reasoning_budget", "reasoning.budget_tokens", "reasoning.budget_tokens must be smaller than the output token limit, which includes thinking.")
		}
		r.Thinking = &thinking{Type: "enabled", BudgetTokens: options.BudgetTokens}
		if effort != "" && !onlyBudget {
			r.outputConfig().Effort = effort
		}
		return nil
	}
	if !onlyBudget {
		r.Thinking = &thinking{Type: "adaptive"}
		if effort != "" {
			r.outputConfig().Effort = effort
		}
		return nil
	}
	// With a budget, the API refuses to combine thinking with a forced tool call.
	if r.ToolChoice != nil && (r.ToolChoice.Type == "any" || r.ToolChoice.Type == "tool") {
		return nil
	}
	// Thinking counts toward the output limit, so leave at least half for the answer.
	wanted := modality.ReasoningBudgetTokens(&modality.ReasoningOptions{Effort: cmp.Or(effort, "medium")})
	if budget := min(wanted, r.MaxTokens/2); budget >= minThinkingBudget {
		r.Thinking = &thinking{Type: "enabled", BudgetTokens: budget}
	}
	return nil
}

// reasoningEffort returns the level for output_config, which also steers how much work
// goes into an answer without thinking.
func reasoningEffort(options *modality.ReasoningOptions) string {
	switch effort := modality.ReasoningEffort(&modality.ReasoningOptions{Effort: options.Effort}); effort {
	case modality.NoReasoning:
		return ""
	case "minimal":
		return "low"
	default:
		return effort
	}
}

func matchesModel(model string, families []string) bool {
	model = strings.ToLower(model)
	return slices.ContainsFunc(families, func(family string) bool { return strings.Contains(model, family) })
}
