package bedrock

import (
	"context"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// EmbedAdapter serves an Amazon Titan Text Embeddings V2 model.
type EmbedAdapter struct {
	client *Client
	model  string
}

func NewEmbedAdapter(client *Client, model string) *EmbedAdapter {
	return &EmbedAdapter{client: client, model: model}
}

type embedRequest struct {
	InputText  string `json:"inputText"`
	Dimensions *int   `json:"dimensions,omitempty"`
	Normalize  bool   `json:"normalize"`
}

type embedResponse struct {
	Embedding           []float32 `json:"embedding"`
	InputTextTokenCount int       `json:"inputTextTokenCount"`
}

// Embed sends one request for each input, since the API takes only one.
func (a *EmbedAdapter) Embed(ctx context.Context, req *modality.EmbedRequest) (*modality.EmbedResponse, error) {
	if req.Dimensions != nil && *req.Dimensions != 256 && *req.Dimensions != 512 && *req.Dimensions != 1024 {
		return nil, apierror.InvalidRequest("invalid_dimensions", "dimensions", "Amazon Titan Text Embeddings V2 only supports dimensions 256, 512, or 1024.")
	}
	inputs := req.Input.Values()
	ctx, release, err := execution.ReserveOutboundAttempts(ctx, len(inputs))
	if err != nil {
		return nil, apierror.ProviderTransportError(err, providerName)
	}
	defer release()

	response := &modality.EmbedResponse{
		Object: "list",
		Data:   make([]modality.Embedding, 0, len(inputs)),
		Model:  core.FirstNonEmpty(req.Model, a.model),
		Usage:  modality.EmbedUsage{Source: modality.TokenCountSourceProviderReported},
	}
	for index, input := range inputs {
		var wire embedResponse
		if err := a.client.JSONValidate(ctx, http.MethodPost, modelPath(req.Model, a.model, "invoke"),
			embedRequest{InputText: input, Dimensions: req.Dimensions, Normalize: true}, &wire, func() error {
				if len(wire.Embedding) == 0 || req.Dimensions != nil && len(wire.Embedding) != *req.Dimensions || wire.InputTextTokenCount < 0 {
					return apierror.InvalidResponse("Amazon Bedrock returned an invalid embedding.")
				}
				return nil
			}, transport.WithRetryable()); err != nil {
			return nil, err
		}
		response.Usage.PromptTokens += wire.InputTextTokenCount
		response.Data = append(response.Data, modality.Embedding{
			Object:    "embedding",
			Index:     index,
			Embedding: modality.NewEmbeddingValues(wire.Embedding, req.EncodingFormat),
		})
	}
	response.Usage.TotalTokens = response.Usage.PromptTokens
	return response, nil
}
