package conversation

import (
	"fmt"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// conversationBudget returns the most that the request can cost with each target.
// Only one of them will be paid, so the estimates of a target form a group, of which
// the most expensive one is reserved.
func conversationBudget(in *parsed, targets []target) endpoint.Budget {
	request := in.request
	// A tokenizer that does not know a character falls back to its bytes, so there are
	// never more tokens than bytes.
	inputTokens := promptBytes(request)
	if in.nativeOnly != nil {
		inputTokens = max(inputTokens, len(in.native)) // has text that the normalized request lacks
	}
	inputTokens += 1024 // for what providers add on their own
	budget := endpoint.Budget{Complete: textOnly(request)}
	for i, t := range targets {
		outputTokens := endpoint.MaxOutputTokens(t.model, request.MaxTokens, 0)
		if outputTokens == 0 {
			budget.Complete = false // nothing limits the answer
		}
		estimate := endpoint.Estimate(t.model)
		estimate.AdmissionGroup = fmt.Sprintf("conversation-target-%d", i)
		estimate.InputTokens = inputTokens
		estimate.OutputTokens = outputTokens
		estimate.ReasoningTokens = outputTokens
		// A provider charges the prompt as ordinary input, as read from its cache, or as
		// written to it for one of two lifetimes.
		cached, written5m, written1h := estimate, estimate, estimate
		cached.CachedInputTokens = inputTokens
		written5m.CacheWrite5mTokens = inputTokens
		written1h.CacheWrite1hTokens = inputTokens
		budget.Estimates = append(budget.Estimates, estimate, cached, written5m, written1h)
	}
	return budget
}

// promptBytes returns the size of everything in the request that a model reads. The
// constants stand for the marks that providers put around each piece.
func promptBytes(request *modality.ChatRequest) int {
	size := 0
	for _, message := range request.Messages {
		size += 32 + len(message.Role) + len(message.Name) + len(message.ToolCallID) + len(message.Refusal)
		if message.Content.Text != nil {
			size += len(*message.Content.Text)
		}
		for _, part := range message.Content.Parts {
			size += 8 + len(part.Text)
		}
		for _, call := range message.ToolCalls {
			size += 32 + len(call.ID) + len(call.Function.Name) + len(call.Function.Arguments) + len(call.ExtraContent)
		}
	}
	for _, tool := range request.Tools {
		size += 64 + len(tool.Function.Name) + len(tool.Function.Description) + len(tool.Function.Parameters)
	}
	if format := request.ResponseFormat; format != nil && format.JSONSchema != nil {
		size += len(format.JSONSchema.Name) + len(format.JSONSchema.Description) + len(format.JSONSchema.Schema)
	}
	return size
}

// textOnly reports whether tokens are all that a provider can charge for the request.
func textOnly(request *modality.ChatRequest) bool {
	for _, message := range request.Messages {
		for _, part := range message.Content.Parts {
			if part.Type != "text" {
				return false
			}
		}
	}
	return !usesHostedTools(request)
}

// countsCover reports whether the token counts of a provider say what the request
// costs. Images and documents are charged as input tokens, like text. Audio and video
// have rates of their own but are not counted apart, and a provider can charge for
// every call of a tool that it hosts.
func countsCover(request *modality.ChatRequest) bool {
	for _, message := range request.Messages {
		for _, part := range message.Content.Parts {
			file := part.Attachment()
			if part.Type != "text" && part.Type != "image_url" && (file == nil || !isReadable(file.MimeType)) {
				return false
			}
		}
	}
	return !usesHostedTools(request)
}

func isReadable(mimeType string) bool {
	kind, subtype, _ := strings.Cut(strings.ToLower(mimeType), "/")
	return kind == "image" || kind == "text" || kind == "application" && (subtype == "pdf" || subtype == "json")
}

func usesHostedTools(request *modality.ChatRequest) bool {
	return slices.ContainsFunc(request.Tools, func(tool modality.ToolDefinition) bool { return tool.Hosted != nil })
}
