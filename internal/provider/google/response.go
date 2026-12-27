package google

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

type generateResponse struct {
	ID             string      `json:"responseId"`
	Candidates     []candidate `json:"candidates"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	Usage *usageMetadata `json:"usageMetadata"`
}

type candidate struct {
	Content      content            `json:"content"`
	FinishReason string             `json:"finishReason"`
	Grounding    *groundingMetadata `json:"groundingMetadata"`
}

type usageMetadata struct {
	Prompt          int          `json:"promptTokenCount"` // includes Cached
	PromptParts     []tokenShare `json:"promptTokensDetails"`
	ToolUsePrompt   int          `json:"toolUsePromptTokenCount"`
	Candidates      int          `json:"candidatesTokenCount"` // excludes Thoughts
	CandidatesParts []tokenShare `json:"candidatesTokensDetails"`
	Thoughts        int          `json:"thoughtsTokenCount"`
	Total           int          `json:"totalTokenCount"`
	Cached          int          `json:"cachedContentTokenCount"`
}

// tokenShare is how much of a count is for one kind of content.
type tokenShare struct {
	Modality string `json:"modality"`
	Tokens   int    `json:"tokenCount"`
}

type groundingMetadata struct {
	Queries []string `json:"webSearchQueries"`
	Chunks  []struct {
		Web struct {
			URI   string `json:"uri"`
			Title string `json:"title"`
		} `json:"web"`
	} `json:"groundingChunks"`
	SearchEntryPoint json.RawMessage `json:"searchEntryPoint"`
}

// answer returns the only candidate that Polaris asks for. A prompt that Google
// refuses has none, and reads as an answer stopped for that reason.
func (r *generateResponse) answer() candidate {
	if len(r.Candidates) > 0 {
		return r.Candidates[0]
	}
	if r.PromptFeedback.BlockReason != "" {
		return candidate{FinishReason: "PROHIBITED_CONTENT"}
	}
	return candidate{}
}

func (r *generateResponse) canonical(model string) (*modality.ChatResponse, error) {
	usage, err := r.Usage.canonical()
	if err != nil {
		return nil, err
	}
	answer := r.answer()
	text, calls := answer.output()
	reason, err := finishReason(answer.FinishReason, len(calls) > 0)
	if err != nil {
		return nil, err
	}
	message := modality.ChatMessage{Role: "assistant", ToolCalls: calls}
	if text != "" {
		message.Content = modality.NewTextContent(text)
	}
	return &modality.ChatResponse{
		ID:      r.ID,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []modality.ChatChoice{{Message: message, FinishReason: reason, Citations: answer.Grounding.citations()}},
		Usage:   usage,
	}, nil
}

// output returns the text and the function calls of an answer without the
// reasoning that led to it.
func (c candidate) output() (string, []modality.ToolCall) {
	var text strings.Builder
	var calls []modality.ToolCall
	for _, piece := range c.Content.Parts {
		if piece.Thought {
			continue
		}
		text.WriteString(piece.Text)
		if piece.FunctionCall == nil {
			continue
		}
		calls = append(calls, modality.ToolCall{
			ID:   core.FirstNonEmpty(piece.FunctionCall.ID, chattools.NewCallID()),
			Type: "function",
			Function: modality.ToolCallFunction{
				Name:      piece.FunctionCall.Name,
				Arguments: chattools.ArgumentsText(piece.FunctionCall.Args),
			},
			ExtraContent: extraContent(piece.ThoughtSignature),
		})
	}
	return text.String(), calls
}

// finishReason translates the reason for which an answer ended. Google has none
// of its own for tool use. A reason that means the model broke down is an error,
// because the answer is of no use and another model may do better.
func finishReason(reason string, calledTools bool) (string, error) {
	switch reason {
	case "STOP":
		if calledTools {
			return "tool_calls", nil
		}
		return "stop", nil
	case "MAX_TOKENS", "CONTINUATION":
		return "length", nil
	case "":
		return "", apierror.InvalidResponse(providerName + " returned an incomplete answer.")
	}
	if refused(reason) {
		return "content_filter", nil
	}
	return "", generationFailed(reason)
}

func refused(reason string) bool {
	switch reason {
	case "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "ESCALATION", "MODEL_ARMOR",
		"IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION":
		return true
	default:
		return false
	}
}

// generationFailed reports an answer that ended for a reason such as
// MALFORMED_FUNCTION_CALL.
func generationFailed(reason string) *apierror.APIError {
	failed := apierror.NewError(http.StatusBadGateway, "provider_error", "provider_generation_failed", "", providerName+" stopped before the answer was complete.")
	failed.Upstream = "finish_reason=" + reason
	return failed
}

func (u *usageMetadata) canonical() (modality.Usage, error) {
	if u == nil {
		return modality.Usage{}, nil
	}
	if min(u.Prompt, u.ToolUsePrompt, u.Candidates, u.Thoughts, u.Total, u.Cached) < 0 {
		return modality.Usage{}, apierror.InvalidResponse(providerName + " returned negative usage counters.")
	}
	// Google bills thinking as output, and what its own tools read as input.
	prompt, completion := u.Prompt+u.ToolUsePrompt, u.Candidates+u.Thoughts
	return modality.Usage{
		PromptTokens:      prompt,
		CompletionTokens:  completion,
		TotalTokens:       max(u.Total, prompt+completion),
		CachedInputTokens: u.Cached,
		ReasoningTokens:   u.Thoughts,
		Source:            modality.TokenCountSourceProviderReported,
	}, nil
}

// forImages counts the tokens of images apart. An answer that does not say what it
// consists of is taken for an image.
func (u *usageMetadata) forImages() (*modality.ImageUsage, error) {
	total, err := u.canonical()
	if u == nil || err != nil {
		return nil, err
	}
	output := u.Candidates
	if len(u.CandidatesParts) > 0 {
		output = min(imageTokens(u.CandidatesParts), u.Candidates)
	}
	return modality.NewImageUsage(total.PromptTokens, imageTokens(u.PromptParts), total.CompletionTokens, output, total.TotalTokens), nil
}

func imageTokens(shares []tokenShare) (tokens int) {
	for _, share := range shares {
		if share.Modality == "IMAGE" {
			tokens += max(share.Tokens, 0)
		}
	}
	return tokens
}

func (m *groundingMetadata) citations() []modality.Citation {
	if m == nil {
		return nil
	}
	var citations []modality.Citation
	for _, query := range m.Queries {
		if strings.TrimSpace(query) != "" {
			citations = append(citations, modality.Citation{Kind: "search_query", Title: query, Provider: "google"})
		}
	}
	for _, chunk := range m.Chunks {
		if chunk.Web.URI != "" {
			citations = append(citations, modality.Citation{Kind: "url", URL: chunk.Web.URI, Title: chunk.Web.Title, Provider: "google"})
		}
	}
	// Google's terms require clients to show this element with a grounded answer.
	if len(m.SearchEntryPoint) > 0 && string(m.SearchEntryPoint) != "null" {
		citations = append(citations, modality.Citation{Kind: "search_query", Provider: "google", RawMeta: m.SearchEntryPoint})
	}
	return citations
}
