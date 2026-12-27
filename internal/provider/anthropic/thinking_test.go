package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestReasoningFollowsTheModelGeneration(t *testing.T) {
	t.Parallel()

	const adaptive, disabled = `{"type":"adaptive"}`, `{"type":"disabled"}`
	for name, tc := range map[string]struct {
		model            string
		reasoning        modality.ReasoningOptions
		maxTokens        int
		choice           string
		thinking, effort string // empty means absent
		code             string
	}{
		"left to the model":              {model: "claude-opus-4-7", thinking: adaptive},
		"left to a budget model":         {model: "claude-haiku-4-5", maxTokens: 64000, thinking: `{"type":"enabled","budget_tokens":4096}`},
		"none":                           {model: "claude-opus-5-5", reasoning: modality.ReasoningOptions{Effort: "none"}, thinking: disabled},
		"disabled":                       {model: "claude-opus-5-5", reasoning: modality.ReasoningOptions{Disabled: true}, thinking: disabled},
		"disabled with an effort":        {model: "claude-opus-5-5", reasoning: modality.ReasoningOptions{Disabled: true, Effort: "high"}, thinking: disabled, effort: "high"},
		"disabled budget model":          {model: "claude-haiku-4-5", reasoning: modality.ReasoningOptions{Disabled: true, Effort: "high"}, thinking: disabled},
		"adaptive 4.6":                   {model: "claude-sonnet-4-6", reasoning: modality.ReasoningOptions{Effort: "medium"}, thinking: adaptive, effort: "medium"},
		"adaptive 4.7":                   {model: "claude-opus-4-7", reasoning: modality.ReasoningOptions{Effort: "xhigh"}, thinking: adaptive, effort: "xhigh"},
		"model released later":           {model: "claude-opus-5-6", reasoning: modality.ReasoningOptions{Effort: "max"}, thinking: adaptive, effort: "max"},
		"minimal is low":                 {model: "claude-haiku-5-5", reasoning: modality.ReasoningOptions{Effort: "minimal"}, thinking: adaptive, effort: "low"},
		"adaptive with forced tool":      {model: "claude-opus-4-7", reasoning: modality.ReasoningOptions{Effort: "low"}, choice: `"required"`, thinking: adaptive, effort: "low"},
		"budget model":                   {model: "claude-haiku-4-5-20251001", reasoning: modality.ReasoningOptions{Effort: "medium"}, maxTokens: 64000, thinking: `{"type":"enabled","budget_tokens":4096}`},
		"budget leaves room":             {model: "claude-haiku-4-5", reasoning: modality.ReasoningOptions{Effort: "high"}, maxTokens: 4096, thinking: `{"type":"enabled","budget_tokens":2048}`},
		"too small to think":             {model: "claude-haiku-4-5", reasoning: modality.ReasoningOptions{Effort: "high"}, maxTokens: 1000},
		"budget with forced tool":        {model: "claude-haiku-4-5", reasoning: modality.ReasoningOptions{Effort: "low"}, choice: `{"type":"function","function":{"name":"now"}}`},
		"budget with any tool":           {model: "claude-haiku-4-5", reasoning: modality.ReasoningOptions{Effort: "low"}, choice: `"required"`},
		"explicit budget":                {model: "claude-opus-4-5-20251101", reasoning: modality.ReasoningOptions{BudgetTokens: 3000, Effort: "high"}, thinking: `{"type":"enabled","budget_tokens":3000}`},
		"explicit budget, transitional":  {model: "claude-opus-4-6", reasoning: modality.ReasoningOptions{BudgetTokens: 3000, Effort: "max"}, thinking: `{"type":"enabled","budget_tokens":3000}`, effort: "max"},
		"explicit budget, adaptive only": {model: "claude-opus-4-7", reasoning: modality.ReasoningOptions{BudgetTokens: 3000}, code: "manual_thinking_not_supported"},
		"budget above limit":             {model: "claude-haiku-4-5", reasoning: modality.ReasoningOptions{BudgetTokens: 4096}, maxTokens: 4096, code: "invalid_reasoning_budget"},
	} {
		t.Run(name, func(t *testing.T) {
			request := userRequest("Hello")
			request.Model, request.MaxTokens, request.Reasoning = "anthropic/"+tc.model, tc.maxTokens, &tc.reasoning
			request.Tools = []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "now"}}}
			request.ToolChoice = json.RawMessage(tc.choice)
			if tc.code != "" {
				requireRejected(t, request, tc.code)
				return
			}
			members := translate(t, request)
			if tc.thinking == "" {
				if members["thinking"] != nil {
					t.Errorf("thinking = %s, want it left out", members["thinking"])
				}
			} else {
				assertJSON(t, members["thinking"], tc.thinking)
			}
			if tc.effort == "" {
				if members["output_config"] != nil {
					t.Errorf("output_config = %s, want it left out", members["output_config"])
				}
			} else {
				assertJSON(t, members["output_config"], `{"effort":"`+tc.effort+`"}`)
			}
		})
	}
}
