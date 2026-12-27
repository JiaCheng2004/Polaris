package anthropic

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
)

type messagesResponse struct {
	ID         string         `json:"id"`
	Content    []contentBlock `json:"content"`
	StopReason string         `json:"stop_reason"`
	Usage      usage          `json:"usage"`
}

// validate checks what the translation relies on. Content may be empty: a model
// can end its turn, or decline, without output.
func (r *messagesResponse) validate() error {
	if strings.TrimSpace(r.ID) == "" || strings.TrimSpace(r.StopReason) == "" {
		return apierror.InvalidResponse("Anthropic returned an incomplete message.")
	}
	if r.Usage.negative() {
		return apierror.InvalidResponse("Anthropic returned negative usage counters.")
	}
	for _, block := range r.Content {
		if block.Type == "tool_use" && (strings.TrimSpace(block.ID) == "" || strings.TrimSpace(block.Name) == "") {
			return apierror.InvalidResponse("Anthropic returned an invalid tool-use block.")
		}
	}
	return nil
}

func (r *messagesResponse) chatResponse(model string) *modality.ChatResponse {
	answer := modality.ChatMessage{Role: "assistant"}
	var text strings.Builder
	var citations []modality.Citation
	for _, block := range r.Content {
		switch block.Type {
		case "text":
			text.WriteString(block.Text)
			citations = append(citations, parseCitations(block.Citations)...)
		case "tool_use":
			answer.ToolCalls = append(answer.ToolCalls, modality.ToolCall{
				ID:       block.ID,
				Type:     "function",
				Function: modality.ToolCallFunction{Name: block.Name, Arguments: chattools.ArgumentsText(block.Input)},
			})
		}
	}
	if text.Len() > 0 {
		answer.Content = modality.NewTextContent(text.String())
	}
	return &modality.ChatResponse{
		ID:      r.ID,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []modality.ChatChoice{{Message: answer, FinishReason: finishReason(r.StopReason), Citations: citations}},
		Usage:   r.Usage.normalized(),
	}
}

// finishReason translates the reasons that have an OpenAI equivalent. A reason
// without one, such as pause_turn, is reported as is instead of as a normal stop.
func finishReason(stopReason string) string {
	switch stopReason {
	case "", "end_turn", "stop_sequence":
		return "stop"
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	default:
		return stopReason
	}
}

func parseCitations(raw json.RawMessage) []modality.Citation {
	var items []json.RawMessage
	_ = json.Unmarshal(raw, &items)
	var citations []modality.Citation
	for _, item := range items {
		if citation, ok := parseCitation(item); ok {
			citations = append(citations, citation)
		}
	}
	return citations
}

func parseCitation(raw json.RawMessage) (modality.Citation, bool) {
	var parsed struct {
		CitedText       string `json:"cited_text"`
		DocumentTitle   string `json:"document_title"`
		Title           string `json:"title"`
		URL             string `json:"url"`
		StartCharIndex  int    `json:"start_char_index"`
		EndCharIndex    int    `json:"end_char_index"`
		StartPageNumber int    `json:"start_page_number"`
		EndPageNumber   int    `json:"end_page_number"`
		StartBlockIndex int    `json:"start_block_index"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return modality.Citation{}, false
	}
	citation := modality.Citation{CitedText: parsed.CitedText, Provider: "anthropic", RawMeta: raw}
	if parsed.URL != "" {
		citation.Kind, citation.Title, citation.URL = "url", parsed.Title, parsed.URL
		return citation, true
	}
	citation.Kind, citation.Title = "block", parsed.DocumentTitle
	if parsed.StartPageNumber > 0 {
		citation.Kind = "page"
	}
	citation.Locator = &modality.CitationLocator{
		StartChar: parsed.StartCharIndex,
		EndChar:   parsed.EndCharIndex,
		PageStart: parsed.StartPageNumber,
		PageEnd:   parsed.EndPageNumber,
		BlockIdx:  parsed.StartBlockIndex,
	}
	return citation, true
}

type usage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheCreation            struct {
		Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
		Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	OutputTokensDetails struct {
		ThinkingTokens int `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

func (u usage) negative() bool {
	return min(u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens,
		u.CacheCreation.Ephemeral5mInputTokens, u.CacheCreation.Ephemeral1hInputTokens,
		u.OutputTokensDetails.ThinkingTokens) < 0
}

// merge folds a later report into u. The counters are cumulative, and an event may
// leave out, or report as zero, what an earlier one established.
func (u *usage) merge(update usage) {
	u.InputTokens = max(u.InputTokens, update.InputTokens)
	u.OutputTokens = max(u.OutputTokens, update.OutputTokens)
	u.CacheReadInputTokens = max(u.CacheReadInputTokens, update.CacheReadInputTokens)
	u.CacheCreationInputTokens = max(u.CacheCreationInputTokens, update.CacheCreationInputTokens)
	u.CacheCreation.Ephemeral5mInputTokens = max(u.CacheCreation.Ephemeral5mInputTokens, update.CacheCreation.Ephemeral5mInputTokens)
	u.CacheCreation.Ephemeral1hInputTokens = max(u.CacheCreation.Ephemeral1hInputTokens, update.CacheCreation.Ephemeral1hInputTokens)
	u.OutputTokensDetails.ThinkingTokens = max(u.OutputTokensDetails.ThinkingTokens, update.OutputTokensDetails.ThinkingTokens)
}

// normalized converts the counters to the gateway convention, in which prompt
// tokens are the grand total and the cache buckets are subsets of it. Anthropic's
// input_tokens leaves out cache reads and writes, so they are folded back in here;
// pricing then bills every token exactly once.
func (u usage) normalized() modality.Usage {
	write5m, write1h := u.CacheCreation.Ephemeral5mInputTokens, u.CacheCreation.Ephemeral1hInputTokens
	// cache_creation_input_tokens is the total across lifetimes. Whatever the
	// breakdown does not explain was written at the default 5m rate.
	write5m += max(0, u.CacheCreationInputTokens-write5m-write1h)
	prompt := u.InputTokens + u.CacheReadInputTokens + write5m + write1h
	return modality.Usage{
		PromptTokens:       prompt,
		CompletionTokens:   u.OutputTokens,
		TotalTokens:        prompt + u.OutputTokens,
		CachedInputTokens:  u.CacheReadInputTokens,
		CacheWrite5mTokens: write5m,
		CacheWrite1hTokens: write1h,
		ReasoningTokens:    min(u.OutputTokensDetails.ThinkingTokens, u.OutputTokens),
	}
}

// reported returns the usage, or nil when the provider has reported none yet.
func (u usage) reported() *modality.Usage {
	normalized := u.normalized()
	if normalized.TotalTokens == 0 {
		return nil
	}
	return &normalized
}
