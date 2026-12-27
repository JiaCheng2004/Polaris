package media

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
	"github.com/gin-gonic/gin"
)

// Embed handles POST /v1/embeddings.
func (h *Handler) Embed(c *gin.Context) error {
	var req modality.EmbedRequest
	if err := endpoint.DecodeJSON(c, &req); err != nil {
		return err
	}
	if err := validateEmbedding(&req); err != nil {
		return err
	}
	var features []string
	if req.Dimensions != nil {
		features = append(features, "custom_dimensions")
	}
	adapter, model, err := endpoint.Select(c, h.deps, endpoint.Selection{
		Endpoint:  "embeddings",
		Model:     req.Model,
		Routing:   req.Routing,
		Modality:  modality.ModalityEmbed,
		Operation: manifest.OperationEmbeddingCreate,
		Features:  features,
	}, (*provider.Registry).GetEmbedAdapter)
	if err != nil {
		return err
	}
	if req.Dimensions != nil && model.Dimensions > 0 && *req.Dimensions > model.Dimensions {
		return apierror.InvalidRequest("invalid_dimensions", "dimensions", "Requested dimensions exceed the model's declared dimensions.")
	}
	req.Model, req.Routing = model.ID, nil

	entry := h.cache.Entry(c, "embeddings", model, req)
	if entry.Serve(c) {
		return nil
	}
	var usage modality.Usage
	response, err := endpoint.Call(c, h.deps, model, endpoint.UpTo(embeddingEstimate(model, req.Input)),
		func(ctx context.Context) (*modality.EmbedResponse, error) { return adapter.Embed(ctx, &req) },
		func(response *modality.EmbedResponse, outcome *middleware.RequestOutcome) {
			response.Model = model.ID
			response.Usage = response.Usage.Normalized()
			usage = modality.Usage{PromptTokens: response.Usage.PromptTokens, TotalTokens: response.Usage.TotalTokens, Source: response.Usage.Source}
			outcome.SetUsage(usage, true)
		})
	if err != nil {
		return err
	}
	body, err := json.Marshal(response)
	if err != nil {
		return err
	}
	entry.Store(c, usage, body)
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
	return nil
}

func validateEmbedding(req *modality.EmbedRequest) error {
	if strings.TrimSpace(req.Model) == "" {
		return apierror.InvalidRequest("missing_model", "model", "Field 'model' is required.")
	}
	if req.Input.Empty() {
		return apierror.InvalidRequest("missing_input", "input", "Field 'input' is required.")
	}
	for _, value := range req.Input.Values() {
		if strings.TrimSpace(value) == "" {
			return apierror.InvalidRequest("invalid_input", "input", "Field 'input' must not contain empty strings.")
		}
	}
	if req.Dimensions != nil && *req.Dimensions <= 0 {
		return apierror.InvalidRequest("invalid_dimensions", "dimensions", "Field 'dimensions' must be greater than zero.")
	}
	switch req.EncodingFormat {
	case "":
		req.EncodingFormat = "float"
	case "float", "base64":
	default:
		return apierror.InvalidRequest("invalid_encoding_format", "encoding_format", "Field 'encoding_format' must be 'float' or 'base64'.")
	}
	return nil
}

// embeddingEstimate is a ceiling: a text has no more tokens than bytes, whatever the
// tokenizer.
func embeddingEstimate(model provider.Model, input modality.EmbedInput) pricing.EstimateRequest {
	estimate := endpoint.Estimate(model)
	estimate.InputTokens = 64
	for _, text := range input.Values() {
		estimate.InputTokens += len(text) + 16
	}
	return estimate
}
