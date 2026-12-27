package openai

import (
	"context"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// CountTokens asks OpenAI how many input tokens req has. Counting is free, and it
// covers images, files, and tools, which no local tokenizer can measure.
func (a *ChatAdapter) CountTokens(ctx context.Context, req *modality.ChatRequest) (*modality.TokenCountResult, error) {
	payload, _, err := newResponsesInput(req, core.ProviderModelName(req.Model, a.model))
	if err != nil {
		return nil, err
	}
	var response struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := a.client.JSONValidate(ctx, http.MethodPost, "/responses/input_tokens", payload, &response, func() error {
		if response.InputTokens <= 0 {
			return invalidResponse("returned no input token count.")
		}
		return nil
	}, transport.WithRetryable()); err != nil {
		return nil, err
	}
	return &modality.TokenCountResult{InputTokens: response.InputTokens, Source: modality.TokenCountSourceProviderReported}, nil
}
