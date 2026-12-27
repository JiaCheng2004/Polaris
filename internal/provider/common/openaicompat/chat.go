package openaicompat

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const chatPath = "/chat/completions"

// ChatAdapter serves one model through the chat completions API.
type ChatAdapter struct {
	client *Client
	model  string
}

func NewChatAdapter(client *Client, model string) *ChatAdapter {
	return &ChatAdapter{client: client, model: model}
}

func (a *ChatAdapter) Complete(ctx context.Context, req *modality.ChatRequest) (*modality.ChatResponse, error) {
	payload, err := a.request(req, false)
	if err != nil {
		return nil, err
	}
	var wire Response
	var response *modality.ChatResponse
	if err := a.client.JSONValidate(ctx, http.MethodPost, chatPath, payload, &wire, func() (err error) {
		response, err = wire.Canonical(a.client.ProviderName(), core.FirstNonEmpty(req.Model, a.model))
		return err
	}, transport.WithRetryable()); err != nil {
		return nil, err
	}
	return response, nil
}

func (a *ChatAdapter) Stream(ctx context.Context, req *modality.ChatRequest) (<-chan modality.ChatChunk, error) {
	payload, err := a.request(req, true)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Stream(ctx, http.MethodPost, chatPath, payload, transport.WithRetryable())
	if err != nil {
		return nil, err
	}
	provider := a.client.ProviderName()
	return streaming.Decode(ctx, provider, resp.Body, modality.FailedChunk, func(dst chan<- modality.ChatChunk) error {
		return DecodeStream(ctx, provider, resp.Body, core.FirstNonEmpty(req.Model, a.model), dst)
	}), nil
}

func (a *ChatAdapter) request(req *modality.ChatRequest, stream bool) (*ChatRequest, error) {
	request, err := NewChatRequest(a.client.ProviderName(), req, core.ProviderModelName(req.Model, a.model), stream)
	if err != nil {
		return nil, err
	}
	request.ReasoningEffort, err = a.client.efforts.Translate(a.client.ProviderName(), request.Model, request.ReasoningEffort)
	if err != nil {
		return nil, err
	}
	if a.client.adjustRequest != nil {
		a.client.adjustRequest(request)
	}
	return request, nil
}

// Response is a chat completion as providers send it. Some report a failure as
// the body of a 200 response, or as one of its choices.
type Response struct {
	ID      string         `json:"id"`
	Created int64          `json:"created"`
	Choices []choice       `json:"choices"`
	Usage   modality.Usage `json:"usage"`
	Error   *WireError     `json:"error"`
}

type choice struct {
	Index        int     `json:"index"`
	Message      message `json:"message"`
	FinishReason string  `json:"finish_reason"`
	// OpenRouter reports a failed upstream here.
	Error *WireError `json:"error"`
}

type message struct {
	Content   *plainText          `json:"content"`
	Refusal   string              `json:"refusal"`
	ToolCalls []modality.ToolCall `json:"tool_calls"`
}

// Canonical validates the response and returns it in Polaris's form. model is
// the ID clients use, which takes the place of the provider's own name.
func (r *Response) Canonical(providerName, model string) (*modality.ChatResponse, error) {
	if r.Error != nil {
		return nil, r.Error.Reported(providerName)
	}
	if len(r.Choices) == 0 {
		return nil, invalidResponse(providerName, "returned a chat response without choices.")
	}
	if negative(r.Usage) {
		return nil, invalidResponse(providerName, "returned negative usage counters.")
	}
	response := &modality.ChatResponse{
		ID:      r.ID,
		Object:  "chat.completion",
		Created: r.Created,
		Model:   model,
		Choices: make([]modality.ChatChoice, 0, len(r.Choices)),
		Usage:   completeUsage(r.Usage),
	}
	if response.Created == 0 {
		response.Created = time.Now().Unix()
	}
	seen := make(map[int]bool, len(r.Choices))
	for _, choice := range r.Choices {
		if choice.Index < 0 || seen[choice.Index] {
			return nil, invalidResponse(providerName, "returned a chat response with an invalid choice index.")
		}
		seen[choice.Index] = true
		canonical, err := choice.canonical(providerName)
		if err != nil {
			return nil, err
		}
		response.Choices = append(response.Choices, canonical)
	}
	return response, nil
}

func (c choice) canonical(providerName string) (modality.ChatChoice, error) {
	if c.Error != nil {
		return modality.ChatChoice{}, c.Error.Reported(providerName)
	}
	switch c.FinishReason {
	case "":
		return modality.ChatChoice{}, invalidResponse(providerName, "returned an incomplete chat choice.")
	case "error":
		return modality.ChatChoice{}, (&WireError{}).Reported(providerName)
	}
	message := modality.ChatMessage{Role: "assistant", Refusal: c.Message.Refusal, ToolCalls: c.Message.ToolCalls}
	if c.Message.Content != nil {
		message.Content = modality.NewTextContent(string(*c.Message.Content))
	}
	for index := range message.ToolCalls {
		call := &message.ToolCalls[index]
		if strings.TrimSpace(call.Function.Name) == "" {
			return modality.ChatChoice{}, invalidResponse(providerName, "returned a tool call without a function name.")
		}
		call.ID = core.FirstNonEmpty(call.ID, chattools.NewCallID())
		call.Type = "function"
		call.ExtraContent = nil // requests would not return it
	}
	return modality.ChatChoice{Index: c.Index, Message: message, FinishReason: finishReason(c.FinishReason)}, nil
}

// finishReason translates the names that some providers have for ordinary reasons.
func finishReason(reason string) string {
	switch reason {
	case "eos", "end_turn":
		return "stop"
	case "model_length":
		return "length"
	case "function_call":
		return "tool_calls"
	default:
		return reason
	}
}

func negative(usage modality.Usage) bool {
	return min(usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens, usage.CachedInputTokens,
		usage.CacheWrite5mTokens, usage.CacheWrite1hTokens, usage.ReasoningTokens) < 0
}

// completeUsage adds the reasoning tokens to the completion where a provider
// counts them only in the total, as xAI does. They are billed as output.
func completeUsage(usage modality.Usage) modality.Usage {
	if usage.ReasoningTokens > 0 && usage.TotalTokens == usage.PromptTokens+usage.CompletionTokens+usage.ReasoningTokens {
		usage.CompletionTokens += usage.ReasoningTokens
	}
	return usage
}

func invalidResponse(providerName, problem string) error {
	return apierror.InvalidResponse(providerName + " " + problem)
}

// plainText is the visible text of a message. Mistral's reasoning models send a
// list of parts instead of a string, in which only the text parts are output.
type plainText string

func (t *plainText) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		*t = plainText(text)
		return nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &parts); err != nil {
		return err
	}
	for _, part := range parts {
		if part.Type == "text" {
			text += part.Text
		}
	}
	*t = plainText(text)
	return nil
}
