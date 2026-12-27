package ollama

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/remotemedia"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const maxStreamLineBytes = 10 << 20

// ChatAdapter serves one model through /api/chat.
type ChatAdapter struct {
	client *Client
	model  string
	media  remotemedia.Client
}

// NewChatAdapter returns an adapter for a model. The API accepts images only as
// part of the request, so the adapter downloads the others through media.
func NewChatAdapter(client *Client, model string, media remotemedia.Client) *ChatAdapter {
	return &ChatAdapter{client: client, model: model, media: media}
}

// Complete implements modality.ChatAdapter.
func (a *ChatAdapter) Complete(ctx context.Context, req *modality.ChatRequest) (*modality.ChatResponse, error) {
	payload, err := a.translateRequest(ctx, req, false)
	if err != nil {
		return nil, err
	}
	var response chatResponse
	err = a.client.JSONValidate(ctx, http.MethodPost, "/chat", payload, &response, func() error {
		if !response.Done {
			return apierror.InvalidResponse("Ollama returned an unfinished response.")
		}
		return response.validate()
	}, transport.WithRetryable())
	if err != nil {
		return nil, err
	}
	answer := modality.ChatMessage{Role: "assistant", Content: modality.NewTextContent(response.Message.Content)}
	for _, call := range response.Message.ToolCalls {
		answer.ToolCalls = append(answer.ToolCalls, modality.ToolCall{ID: call.id(), Type: "function", Function: modality.ToolCallFunction{
			Name:      call.Function.Name,
			Arguments: chattools.ArgumentsText(call.Function.Arguments),
		}})
	}
	return &modality.ChatResponse{
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []modality.ChatChoice{{Message: answer, FinishReason: response.finishReason(len(answer.ToolCalls) > 0)}},
		Usage:   response.usage(),
	}, nil
}

// Stream implements modality.ChatAdapter.
func (a *ChatAdapter) Stream(ctx context.Context, req *modality.ChatRequest) (<-chan modality.ChatChunk, error) {
	payload, err := a.translateRequest(ctx, req, true)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Stream(ctx, http.MethodPost, "/chat", payload, transport.WithAccept("application/x-ndjson"), transport.WithRetryable())
	if err != nil {
		return nil, err
	}
	return streaming.Decode(ctx, providerName, resp.Body, modality.FailedChunk, func(dst chan<- modality.ChatChunk) error {
		return decodeStream(ctx, resp.Body, req.Model, dst)
	}), nil
}

// chatResponse is a whole answer, or one line of a stream.
type chatResponse struct {
	Message      message `json:"message"`
	Done         bool    `json:"done"`
	DoneReason   string  `json:"done_reason"`
	PromptTokens int     `json:"prompt_eval_count"`
	CachedTokens int     `json:"prompt_eval_cached_count"` // part of PromptTokens
	OutputTokens int     `json:"eval_count"`
	Error        string  `json:"error"`
}

func (r chatResponse) validate() error {
	if min(r.PromptTokens, r.CachedTokens, r.OutputTokens) < 0 {
		return apierror.InvalidResponse("Ollama reported a negative token count.")
	}
	for _, call := range r.Message.ToolCalls {
		if call.Function.Name == "" {
			return apierror.InvalidResponse("Ollama returned a tool call without a function name.")
		}
	}
	return nil
}

// finishReason translates done_reason, which has no value for tool use.
func (r chatResponse) finishReason(calledTools bool) string {
	switch {
	case r.DoneReason != "" && r.DoneReason != "stop":
		return r.DoneReason
	case calledTools:
		return "tool_calls"
	default:
		return "stop"
	}
}

func (r chatResponse) usage() modality.Usage {
	if r.PromptTokens+r.OutputTokens == 0 {
		return modality.Usage{}
	}
	return modality.Usage{
		PromptTokens:      r.PromptTokens,
		CompletionTokens:  r.OutputTokens,
		TotalTokens:       r.PromptTokens + r.OutputTokens,
		CachedInputTokens: min(r.CachedTokens, r.PromptTokens),
		Source:            modality.TokenCountSourceProviderReported,
	}
}

// id returns the identifier of a call. Older servers do not assign any.
func (c toolCall) id() string {
	if c.ID == "" {
		return chattools.NewCallID()
	}
	return c.ID
}

// decodeStream reads the answer from a body with one JSON document per line. Every
// tool call arrives whole.
func decodeStream(ctx context.Context, body io.Reader, model string, dst chan<- modality.ChatChunk) error {
	lines := bufio.NewScanner(body)
	lines.Buffer(nil, maxStreamLineBytes)
	next := modality.ChatChunk{Object: "chat.completion.chunk", Created: time.Now().Unix(), Model: model}
	role, toolCalls := "assistant", 0
	for lines.Scan() {
		line := bytes.TrimSpace(lines.Bytes())
		if len(line) == 0 {
			continue
		}
		var response chatResponse
		if err := json.Unmarshal(line, &response); err != nil {
			return streaming.Malformed(providerName, err)
		}
		if response.Error != "" {
			return apierror.ProviderReportedError(providerName, apierror.ProviderErrorDetails{Message: response.Error})
		}
		if err := response.validate(); err != nil {
			return err
		}
		delta := modality.ChatDelta{Role: role, Content: response.Message.Content}
		role = ""
		for _, call := range response.Message.ToolCalls {
			delta.ToolCalls = append(delta.ToolCalls, modality.ToolCallDelta{Index: toolCalls, ID: call.id(), Type: "function", Function: modality.ToolCallFunctionDelta{
				Name:      call.Function.Name,
				Arguments: chattools.ArgumentsText(call.Function.Arguments),
			}})
			toolCalls++
		}
		choice := modality.ChatChunkChoice{Delta: delta}
		if response.Done {
			reason := response.finishReason(toolCalls > 0)
			choice.FinishReason = &reason
			if usage := response.usage(); usage.TotalTokens > 0 {
				next.Usage = &usage
			}
		} else if delta.Role == "" && delta.Content == "" && len(delta.ToolCalls) == 0 {
			continue // the model is thinking
		}
		next.Choices = []modality.ChatChunkChoice{choice}
		if err := streaming.Send(ctx, dst, next); err != nil || response.Done {
			return err
		}
	}
	switch err := lines.Err(); {
	case err == nil:
		return streaming.Incomplete(providerName)
	case errors.Is(err, bufio.ErrTooLong):
		return transport.ResponseTooLargeError(providerName, "stream event", maxStreamLineBytes)
	default:
		return apierror.ProviderTransportError(err, providerName)
	}
}
