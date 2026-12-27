package google

import (
	"context"
	"math"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// EmbedAdapter serves one embedding model.
type EmbedAdapter struct {
	client *Client
	model  string
}

func NewEmbedAdapter(client *Client, model string) *EmbedAdapter {
	return &EmbedAdapter{client: client, model: model}
}

type batchEmbedRequest struct {
	Requests []embedRequest `json:"requests"`
}

type embedRequest struct {
	Model      string  `json:"model"`
	Content    content `json:"content"`
	Dimensions *int    `json:"outputDimensionality,omitempty"`
}

type batchEmbedResponse struct {
	Embeddings []struct {
		Values []float32 `json:"values"`
	} `json:"embeddings"`
	Usage *struct {
		Prompt int `json:"promptTokenCount"`
	} `json:"usageMetadata"`
}

// Embed always uses the batch method, which also takes a single input.
func (a *EmbedAdapter) Embed(ctx context.Context, req *modality.EmbedRequest) (*modality.EmbedResponse, error) {
	model := core.ProviderModelName(req.Model, a.model)
	inputs := req.Input.Values()
	payload := batchEmbedRequest{Requests: make([]embedRequest, len(inputs))}
	for index, input := range inputs {
		payload.Requests[index] = embedRequest{Model: "models/" + model, Content: content{Parts: []part{{Text: input}}}, Dimensions: req.Dimensions}
	}
	var response batchEmbedResponse
	if err := a.client.JSONValidate(ctx, http.MethodPost, methodPath(model, "batchEmbedContents"), payload, &response, func() error {
		return response.validate(len(inputs), req.Dimensions)
	}, transport.WithRetryable()); err != nil {
		return nil, err
	}

	result := &modality.EmbedResponse{
		Object: "list",
		Data:   make([]modality.Embedding, len(inputs)),
		Model:  core.FirstNonEmpty(req.Model, a.model),
	}
	for index, embedding := range response.Embeddings {
		if req.Dimensions != nil {
			normalize(embedding.Values)
		}
		result.Data[index] = modality.Embedding{
			Object:    "embedding",
			Index:     index,
			Embedding: modality.NewEmbeddingValues(embedding.Values, req.EncodingFormat),
		}
	}
	if response.Usage != nil {
		result.Usage = modality.EmbedUsage{
			PromptTokens: response.Usage.Prompt,
			TotalTokens:  response.Usage.Prompt,
			Source:       modality.TokenCountSourceProviderReported,
		}
	}
	return result, nil
}

func (r *batchEmbedResponse) validate(inputs int, dimensions *int) error {
	if len(r.Embeddings) != inputs || inputs == 0 {
		return apierror.InvalidResponse(providerName + " returned a different number of embeddings than were requested.")
	}
	size := len(r.Embeddings[0].Values)
	if dimensions != nil {
		size = *dimensions
	}
	for _, embedding := range r.Embeddings {
		if len(embedding.Values) == 0 || len(embedding.Values) != size {
			return apierror.InvalidResponse(providerName + " returned embeddings of another size than requested.")
		}
	}
	if r.Usage != nil && r.Usage.Prompt < 0 {
		return apierror.InvalidResponse(providerName + " returned negative usage counters.")
	}
	return nil
}

// normalize scales a vector to unit length, on which clients rely that compare
// vectors by their dot product. Google leaves this to the caller for the shorter
// vectors of gemini-embedding-001. It changes nothing for vectors of other
// models, which have unit length already.
func normalize(vector []float32) {
	var squares float64
	for _, value := range vector {
		squares += float64(value) * float64(value)
	}
	if squares == 0 {
		return
	}
	scale := 1 / math.Sqrt(squares)
	for index, value := range vector {
		vector[index] = float32(float64(value) * scale)
	}
}
