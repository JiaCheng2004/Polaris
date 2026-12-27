package google

import (
	"encoding/json"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
)

const (
	// maxDerivedBudget is the largest budget that every model with budgets takes.
	maxDerivedBudget = 24576

	// unverifiedSignature is Google's documented stand-in for the signature of a
	// function call that the caller cannot return, for example because another
	// provider's model made the call. Without any signature the API refuses the
	// request.
	unverifiedSignature = "skip_thought_signature_validator"
)

// efforts are the thinking levels, for models that do not take a budget. None of them
// can be told not to think.
var efforts = chattools.Efforts{
	{Model: "gemini-4-carbon", Levels: []string{"low", "medium", "high"}},
	{Model: "gemini-4", Levels: []string{"low", "medium", "high", "xhigh"}},
	{Model: "gemini-helium", Levels: []string{"minimal", "low", "medium", "high", "xhigh"}},
	{Model: "gemini-3.8", Levels: []string{"low", "medium", "high"}},
	{Model: "gemini-3.1-pro", Levels: []string{"low", "medium", "high"}},
	{Model: "gemini-3-pro", Levels: []string{"low", "high"}},
	{Model: "gemini-3", Levels: []string{"minimal", "low", "medium", "high"}},
	{Levels: []string{"low", "medium", "high"}},
}

type thinkingConfig struct {
	Level  string `json:"thinkingLevel,omitempty"`
	Budget *int   `json:"thinkingBudget,omitempty"` // 0 means no thinking
}

// takesThinkingBudget reports whether a model belongs to the generations that
// know neither thinking levels nor the check of thought signatures. The list is
// closed.
func takesThinkingBudget(model string) bool {
	for _, generation := range []string{"gemini-1", "gemini-2", "gemini-robotics-er-1"} {
		if strings.HasPrefix(model, generation) {
			return true
		}
	}
	return false
}

// newThinkingConfig expresses reasoning options in the terms of the model. The
// API refuses a level together with a budget, so a level, which later models
// prefer, stands for both.
func newThinkingConfig(model string, options *modality.ReasoningOptions) (*thinkingConfig, error) {
	effort := modality.ReasoningEffort(options)
	switch {
	case options == nil:
		return nil, nil
	case effort == modality.NoReasoning && takesThinkingBudget(model):
		return &thinkingConfig{Budget: new(0)}, nil
	case options.BudgetTokens > 0 && (effort == "" || takesThinkingBudget(model)):
		return &thinkingConfig{Budget: &options.BudgetTokens}, nil
	case effort == "":
		return nil, nil
	case takesThinkingBudget(model):
		return &thinkingConfig{Budget: new(min(modality.ReasoningBudgetTokens(options), maxDerivedBudget))}, nil
	}
	level, err := efforts.Translate("Google", model, effort)
	if err != nil {
		return nil, err
	}
	return &thinkingConfig{Level: strings.ToUpper(level)}, nil
}

// signedCall is the extra content of a tool call, in the form that Google's own
// OpenAI-compatible API gives it.
type signedCall struct {
	Google struct {
		ThoughtSignature string `json:"thought_signature"`
	} `json:"google"`
}

func thoughtSignature(call modality.ToolCall) string {
	var signed signedCall
	_ = json.Unmarshal(call.ExtraContent, &signed)
	return signed.Google.ThoughtSignature
}

func extraContent(signature string) json.RawMessage {
	if signature == "" {
		return nil
	}
	var signed signedCall
	signed.Google.ThoughtSignature = signature
	encoded, _ := json.Marshal(signed)
	return encoded
}
