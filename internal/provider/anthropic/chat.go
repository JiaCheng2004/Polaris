package anthropic

import (
	"context"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const fallbackMaxTokens = 4096

// ChatAdapter serves chat requests and native Messages requests for one model.
type ChatAdapter struct {
	client *Client
	model  string
	// maxTokens is sent when a request sets no limit, because the API requires one.
	maxTokens int
}

func NewChatAdapter(client *Client, model string, maxTokens int) *ChatAdapter {
	if maxTokens <= 0 {
		maxTokens = fallbackMaxTokens
	}
	return &ChatAdapter{client: client, model: model, maxTokens: maxTokens}
}

func (a *ChatAdapter) Complete(ctx context.Context, req *modality.ChatRequest) (*modality.ChatResponse, error) {
	payload, err := a.translateRequest(req, false)
	if err != nil {
		return nil, err
	}
	var response messagesResponse
	if err := a.client.JSONValidate(ctx, http.MethodPost, "/v1/messages", payload, &response, response.validate,
		withBetas(requestBetas(req)...), transport.WithRetryable()); err != nil {
		return nil, err
	}
	return response.chatResponse(core.FirstNonEmpty(req.Model, a.model)), nil
}

func (a *ChatAdapter) Stream(ctx context.Context, req *modality.ChatRequest) (<-chan modality.ChatChunk, error) {
	payload, err := a.translateRequest(req, true)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Stream(ctx, http.MethodPost, "/v1/messages", payload,
		withBetas(requestBetas(req)...), transport.WithRetryable())
	if err != nil {
		return nil, err
	}
	return streaming.Decode(ctx, a.client.ProviderName(), resp.Body, modality.FailedChunk, func(dst chan<- modality.ChatChunk) error {
		return decodeStream(ctx, resp.Body, core.FirstNonEmpty(req.Model, a.model), dst)
	}), nil
}

// CountTokens asks the API how many input tokens a request holds.
func (a *ChatAdapter) CountTokens(ctx context.Context, req *modality.ChatRequest) (*modality.TokenCountResult, error) {
	translated, err := a.translateRequest(req, false)
	if err != nil {
		return nil, err
	}
	payload := countTokensRequest{
		Model:      translated.Model,
		Messages:   translated.Messages,
		System:     translated.System,
		Tools:      translated.Tools,
		ToolChoice: translated.ToolChoice,
	}
	var response struct {
		InputTokens *int `json:"input_tokens"`
	}
	if err := a.client.JSONValidate(ctx, http.MethodPost, "/v1/messages/count_tokens", payload, &response, func() error {
		if response.InputTokens == nil || *response.InputTokens < 0 {
			return apierror.InvalidResponse("Anthropic returned an invalid token count.")
		}
		return nil
	}, withBetas(requestBetas(req)...), transport.WithRetryable()); err != nil {
		return nil, err
	}
	return &modality.TokenCountResult{
		InputTokens: *response.InputTokens,
		Source:      modality.TokenCountSourceProviderReported,
		Notes: []string{
			"input tokens were returned by Anthropic's native token counting endpoint",
			"output_tokens_estimate remains a Polaris estimate derived from max_tokens limits",
		},
	}, nil
}

func (a *ChatAdapter) wireModel(requestModel string) string {
	return core.ProviderModelName(requestModel, a.model)
}
