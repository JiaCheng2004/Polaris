package google

import (
	"context"
	"net/http"
	"net/url"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// ChatAdapter serves one model through generateContent.
type ChatAdapter struct {
	client *Client
	model  string
}

func NewChatAdapter(client *Client, model string) *ChatAdapter {
	return &ChatAdapter{client: client, model: model}
}

func (a *ChatAdapter) Complete(ctx context.Context, req *modality.ChatRequest) (*modality.ChatResponse, error) {
	model := core.ProviderModelName(req.Model, a.model)
	payload, err := translateRequest(model, req)
	if err != nil {
		return nil, err
	}
	var response generateResponse
	var answer *modality.ChatResponse
	if err := a.client.JSONValidate(ctx, http.MethodPost, methodPath(model, "generateContent"), payload, &response, func() (err error) {
		answer, err = response.canonical(core.FirstNonEmpty(req.Model, a.model))
		return err
	}, transport.WithRetryable()); err != nil {
		return nil, err
	}
	return answer, nil
}

func (a *ChatAdapter) Stream(ctx context.Context, req *modality.ChatRequest) (<-chan modality.ChatChunk, error) {
	model := core.ProviderModelName(req.Model, a.model)
	payload, err := translateRequest(model, req)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Stream(ctx, http.MethodPost, methodPath(model, "streamGenerateContent"), payload,
		transport.WithQuery(url.Values{"alt": {"sse"}}), transport.WithAccept("text/event-stream"), transport.WithRetryable())
	if err != nil {
		return nil, err
	}
	return streaming.Decode(ctx, providerName, resp.Body, modality.FailedChunk, func(dst chan<- modality.ChatChunk) error {
		return decodeStream(ctx, resp.Body, core.FirstNonEmpty(req.Model, a.model), dst)
	}), nil
}

type countTokensRequest struct {
	Request *generateRequest `json:"generateContentRequest"`
}

type countTokensResponse struct {
	Total int `json:"totalTokens"`
}

func (a *ChatAdapter) CountTokens(ctx context.Context, req *modality.ChatRequest) (*modality.TokenCountResult, error) {
	model := core.ProviderModelName(req.Model, a.model)
	payload, err := translateRequest(model, req)
	if err != nil {
		return nil, err
	}
	payload.Model = "models/" + model
	var response countTokensResponse
	if err := a.client.JSONValidate(ctx, http.MethodPost, methodPath(model, "countTokens"), countTokensRequest{Request: payload}, &response, func() error {
		if response.Total < 0 {
			return apierror.InvalidResponse(providerName + " returned a negative token count.")
		}
		return nil
	}, transport.WithRetryable()); err != nil {
		return nil, err
	}
	return &modality.TokenCountResult{
		InputTokens: response.Total,
		Source:      modality.TokenCountSourceProviderReported,
		Notes: []string{
			"input tokens were returned by Gemini's native countTokens endpoint",
			"output_tokens_estimate remains a Polaris estimate derived from max_output_tokens limits",
		},
	}, nil
}
