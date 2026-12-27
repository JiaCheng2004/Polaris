package bytedance

import (
	"context"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

type ChatAdapter struct {
	client   *Client
	model    string
	endpoint string
}

func NewChatAdapter(client *Client, model string, endpoint string) *ChatAdapter {
	return &ChatAdapter{
		client:   client,
		model:    model,
		endpoint: endpoint,
	}
}

func (a *ChatAdapter) Complete(ctx context.Context, req *modality.ChatRequest) (*modality.ChatResponse, error) {
	payload, err := a.request(req, false)
	if err != nil {
		return nil, err
	}
	var wire openaicompat.Response
	var response *modality.ChatResponse
	if err := a.client.JSONValidate(ctx, a.endpoint, "/chat/completions", payload, &wire, func() (err error) {
		response, err = wire.Canonical("ByteDance", core.FirstNonEmpty(req.Model, a.model))
		return err
	}); err != nil {
		return nil, err
	}
	return response, nil
}

func (a *ChatAdapter) Stream(ctx context.Context, req *modality.ChatRequest) (<-chan modality.ChatChunk, error) {
	payload, err := a.request(req, true)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Stream(ctx, a.endpoint, "/chat/completions", payload)
	if err != nil {
		return nil, err
	}
	return streaming.Decode(ctx, "ByteDance", resp.Body, modality.FailedChunk, func(dst chan<- modality.ChatChunk) error {
		return openaicompat.DecodeStream(ctx, "ByteDance", resp.Body, core.FirstNonEmpty(req.Model, a.model), dst)
	}), nil
}

func (a *ChatAdapter) request(req *modality.ChatRequest, stream bool) (*openaicompat.ChatRequest, error) {
	request, err := openaicompat.NewChatRequest("ByteDance", req, providerChatModelName(req.Model, a.model), stream)
	if err != nil {
		return nil, err
	}
	// Ark controls thinking through members of its own.
	if request.ReasoningEffort == modality.NoReasoning {
		return nil, chattools.AlwaysReasons("ByteDance")
	}
	request.ReasoningEffort = ""
	return request, nil
}
