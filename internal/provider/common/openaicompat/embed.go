package openaicompat

import (
	"cmp"
	"context"
	"encoding/base64"
	"net/http"
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// EmbedAdapter serves one model through the embeddings API.
type EmbedAdapter struct {
	client *Client
	model  string
}

func NewEmbedAdapter(client *Client, model string) *EmbedAdapter {
	return &EmbedAdapter{client: client, model: model}
}

type embedRequest struct {
	Model          string              `json:"model"`
	Input          modality.EmbedInput `json:"input"`
	Dimensions     *int                `json:"dimensions,omitempty"`
	EncodingFormat string              `json:"encoding_format,omitempty"`
	User           string              `json:"user,omitempty"`
}

type embedResponse struct {
	Data  []embedVector       `json:"data"`
	Usage modality.EmbedUsage `json:"usage"`
	Error *WireError          `json:"error"`
}

type embedVector struct {
	Index     int                      `json:"index"`
	Embedding modality.EmbeddingValues `json:"embedding"`
}

func (a *EmbedAdapter) Embed(ctx context.Context, req *modality.EmbedRequest) (*modality.EmbedResponse, error) {
	payload := embedRequest{
		Model:          core.ProviderModelName(req.Model, a.model),
		Input:          req.Input,
		Dimensions:     req.Dimensions,
		EncodingFormat: req.EncodingFormat,
		User:           req.User,
	}
	var wire embedResponse
	var data []modality.Embedding
	if err := a.client.JSONValidate(ctx, http.MethodPost, "/embeddings", payload, &wire, func() (err error) {
		data, err = wire.vectors(a.client.ProviderName(), len(req.Input.Values()), req.Dimensions)
		return err
	}, transport.WithRetryable()); err != nil {
		return nil, err
	}
	usage := wire.Usage
	usage.TotalTokens = max(usage.TotalTokens, usage.PromptTokens)
	return &modality.EmbedResponse{
		Object: "list",
		Data:   data,
		Model:  core.FirstNonEmpty(req.Model, a.model),
		Usage:  usage,
	}, nil
}

// vectors returns one vector per input, in input order. A vector attributed to
// the wrong input would corrupt a client's index without any visible error, so
// everything that could cause that is refused.
func (r *embedResponse) vectors(providerName string, inputs int, dimensions *int) ([]modality.Embedding, error) {
	if r.Error != nil {
		return nil, r.Error.Reported(providerName)
	}
	if inputs == 0 || len(r.Data) != inputs {
		return nil, invalidResponse(providerName, "returned a different number of embeddings than were requested.")
	}
	if min(r.Usage.PromptTokens, r.Usage.TotalTokens) < 0 {
		return nil, invalidResponse(providerName, "returned negative usage counters.")
	}
	// Some servers omit the index, or send zero with every vector.
	indexed := slices.ContainsFunc(r.Data, func(item embedVector) bool { return item.Index != 0 })
	vectors := make([]modality.Embedding, len(r.Data))
	for position, item := range r.Data {
		vectors[position] = modality.Embedding{Object: "embedding", Index: position, Embedding: item.Embedding}
		if indexed {
			vectors[position].Index = item.Index
		}
	}
	slices.SortStableFunc(vectors, func(a, b modality.Embedding) int { return cmp.Compare(a.Index, b.Index) })

	length := vectorLength(vectors[0].Embedding)
	if dimensions != nil && length != *dimensions {
		return nil, invalidResponse(providerName, "returned embeddings of another size than requested.")
	}
	for position, vector := range vectors {
		if vector.Index != position {
			return nil, invalidResponse(providerName, "returned embeddings with invalid indexes.")
		}
		if size := vectorLength(vector.Embedding); size == 0 || size != length {
			return nil, invalidResponse(providerName, "returned an invalid embedding.")
		}
	}
	return vectors, nil
}

// vectorLength returns the number of dimensions, or 0 for a malformed vector.
func vectorLength(values modality.EmbeddingValues) int {
	if values.Base64 == "" {
		return len(values.Float32)
	}
	decoded, err := base64.StdEncoding.DecodeString(values.Base64)
	if err != nil || len(decoded)%4 != 0 {
		return 0
	}
	return len(decoded) / 4
}
