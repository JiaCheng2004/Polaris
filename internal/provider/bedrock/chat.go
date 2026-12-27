package bedrock

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/remotemedia"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// ChatAdapter serves one model through the Converse API.
type ChatAdapter struct {
	client *Client
	model  string
	media  remotemedia.Client
}

// NewChatAdapter returns the adapter for a model. The API accepts images only as
// part of the request, so the adapter downloads the others through media.
func NewChatAdapter(client *Client, model string, media remotemedia.Client) *ChatAdapter {
	return &ChatAdapter{client: client, model: model, media: media}
}

type converseResponse struct {
	Output struct {
		Message message `json:"message"`
	} `json:"output"`
	StopReason string `json:"stopReason"`
	Usage      usage  `json:"usage"`
}

type usage struct {
	InputTokens           int `json:"inputTokens"`
	OutputTokens          int `json:"outputTokens"`
	CacheReadInputTokens  int `json:"cacheReadInputTokens"`
	CacheWriteInputTokens int `json:"cacheWriteInputTokens"`
}

func (u usage) negative() bool {
	return min(u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheWriteInputTokens) < 0
}

// canonical converts to the gateway's convention, in which prompt tokens include
// the cache reads and writes that inputTokens leaves out.
func (u usage) canonical() modality.Usage {
	prompt := u.InputTokens + u.CacheReadInputTokens + u.CacheWriteInputTokens
	return modality.Usage{
		PromptTokens:       prompt,
		CompletionTokens:   u.OutputTokens,
		TotalTokens:        prompt + u.OutputTokens,
		CachedInputTokens:  u.CacheReadInputTokens,
		CacheWrite5mTokens: u.CacheWriteInputTokens,
		Source:             modality.TokenCountSourceProviderReported,
	}
}

func (a *ChatAdapter) Complete(ctx context.Context, req *modality.ChatRequest) (*modality.ChatResponse, error) {
	payload, err := a.translateRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	var wire converseResponse
	var response *modality.ChatResponse
	if err := a.client.JSONValidate(ctx, http.MethodPost, modelPath(req.Model, a.model, "converse"), payload, &wire, func() (err error) {
		response, err = wire.canonical(core.FirstNonEmpty(req.Model, a.model))
		return err
	}, transport.WithRetryable()); err != nil {
		return nil, err
	}
	return response, nil
}

func (a *ChatAdapter) Stream(ctx context.Context, req *modality.ChatRequest) (<-chan modality.ChatChunk, error) {
	payload, err := a.translateRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Stream(ctx, http.MethodPost, modelPath(req.Model, a.model, "converse-stream"), payload,
		transport.WithAccept("application/vnd.amazon.eventstream"), transport.WithRetryable())
	if err != nil {
		return nil, err
	}
	return streaming.Decode(ctx, providerName, resp.Body, modality.FailedChunk, func(dst chan<- modality.ChatChunk) error {
		return decodeStream(ctx, resp.Body, core.FirstNonEmpty(req.Model, a.model), dst)
	}), nil
}

// canonical accepts a message without content: the model may end its turn, or a
// guardrail may stop it, before it writes anything.
func (r *converseResponse) canonical(model string) (*modality.ChatResponse, error) {
	if r.Output.Message.Role == "" || r.StopReason == "" {
		return nil, apierror.InvalidResponse("Amazon Bedrock returned an incomplete Converse response.")
	}
	if r.Usage.negative() {
		return nil, apierror.InvalidResponse("Amazon Bedrock returned negative usage counters.")
	}
	answer := modality.ChatMessage{Role: "assistant"}
	var text strings.Builder
	for _, block := range r.Output.Message.Content {
		text.WriteString(block.Text)
		if block.ToolUse == nil {
			continue
		}
		if block.ToolUse.ToolUseID == "" || block.ToolUse.Name == "" {
			return nil, apierror.InvalidResponse("Amazon Bedrock returned a tool call without an ID or a name.")
		}
		answer.ToolCalls = append(answer.ToolCalls, modality.ToolCall{
			ID:   block.ToolUse.ToolUseID,
			Type: "function",
			Function: modality.ToolCallFunction{
				Name:      block.ToolUse.Name,
				Arguments: chattools.ArgumentsText(block.ToolUse.Input),
			},
		})
	}
	if text.Len() > 0 {
		answer.Content = modality.NewTextContent(text.String())
	}
	return &modality.ChatResponse{
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []modality.ChatChoice{{Message: answer, FinishReason: finishReason(r.StopReason)}},
		Usage:   r.Usage.canonical(),
	}, nil
}

func finishReason(stopReason string) string {
	switch stopReason {
	case "", "end_turn", "stop_sequence":
		return "stop"
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "guardrail_intervened", "content_filtered":
		return "content_filter"
	default:
		return stopReason
	}
}
