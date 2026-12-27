package media

import (
	"cmp"
	"context"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/gateway/responsecache"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
	"github.com/gin-gonic/gin"
)

const maxImagesPerRequest = 10

// GenerateImages handles POST /v1/images/generations.
func (h *Handler) GenerateImages(c *gin.Context) error {
	var req modality.ImageRequest
	if err := endpoint.DecodeJSON(c, &req); err != nil {
		return err
	}
	if err := validateImages(req.Model, req.Prompt, &req.N, &req.ResponseFormat); err != nil {
		return err
	}
	for _, image := range req.ReferenceImages {
		if strings.TrimSpace(image) == "" {
			return apierror.InvalidRequest("invalid_reference_images", "reference_images", "Field 'reference_images' must not contain empty entries.")
		}
		if err := endpoint.CheckReference("reference_images", image); err != nil {
			return err
		}
	}
	wanted := endpoint.Selection{
		Endpoint:     "images",
		Model:        req.Model,
		Routing:      req.Routing,
		Modality:     modality.ModalityImage,
		Capabilities: []modality.Capability{modality.CapabilityGeneration},
		Operation:    manifest.OperationImageGenerate,
	}
	references := len(req.ReferenceImages) > 0
	if references {
		wanted.Capabilities = append(wanted.Capabilities, modality.CapabilityMultiReference)
		wanted.Features = append(wanted.Features, "reference_images")
	}
	adapter, model, err := endpoint.Select(c, h.deps, wanted, (*provider.Registry).GetImageAdapter)
	if err != nil {
		return err
	}
	req.Model, req.Routing = model.ID, nil
	return h.makeImages(c, model, req.Prompt, req.N, references, func(ctx context.Context) (*modality.ImageResponse, error) {
		return adapter.Generate(ctx, &req)
	})
}

// EditImage handles POST /v1/images/edits.
func (h *Handler) EditImage(c *gin.Context) error {
	req, err := readImageEdit(c)
	if err != nil {
		return err
	}
	wanted := endpoint.Selection{
		Endpoint:     "images",
		Model:        req.Model,
		Routing:      req.Routing,
		Modality:     modality.ModalityImage,
		Capabilities: []modality.Capability{modality.CapabilityEditing},
		Operation:    manifest.OperationImageEdit,
	}
	if len(req.Mask) > 0 {
		wanted.Features = append(wanted.Features, "mask")
	}
	adapter, model, err := endpoint.Select(c, h.deps, wanted, (*provider.Registry).GetImageAdapter)
	if err != nil {
		return err
	}
	req.Model, req.Routing = model.ID, nil
	return h.makeImages(c, model, req.Prompt, req.N, true, func(ctx context.Context) (*modality.ImageResponse, error) {
		return adapter.Edit(ctx, req)
	})
}

// makeImages answers with the images that invoke makes. The same request gives other
// images each time, so that they are never taken from the cache.
func (h *Handler) makeImages(c *gin.Context, model provider.Model, prompt string, count int, sent bool, invoke func(context.Context) (*modality.ImageResponse, error)) error {
	snapshot, err := endpoint.Snapshot(c, h.deps.Runtime)
	if err != nil {
		return err
	}
	estimate, tokens := imageEstimate(snapshot.Pricing, model, prompt, count, sent)
	responsecache.Bypass(c)
	response, err := endpoint.Call(c, h.deps, model, endpoint.Budget{Complete: !tokens, Estimates: []pricing.EstimateRequest{estimate}}, invoke,
		func(response *modality.ImageResponse, outcome *middleware.RequestOutcome) {
			outcome.Images = len(response.Data)
			usage := response.Usage
			if usage == nil {
				outcome.UsageComplete = !tokens && estimate.InputTokens == 0
				return
			}
			outcome.PromptTokens, outcome.InputImageTokens = usage.InputTokensDetails.TextTokens, usage.InputTokensDetails.ImageTokens
			outcome.CompletionTokens, outcome.OutputImageTokens = usage.OutputTokensDetails.TextTokens, usage.OutputTokensDetails.ImageTokens
			outcome.TotalTokens, outcome.TokenSource = usage.TotalTokens, modality.TokenCountSourceProviderReported
			outcome.UsageComplete = true
		})
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, response)
	return nil
}

// imageEstimate says what the images can cost at most. If the provider charges for
// tokens other than those of the prompt, nobody knows before the images are made.
func imageEstimate(prices pricing.Estimator, model provider.Model, prompt string, count int, sent bool) (estimate pricing.EstimateRequest, tokens bool) {
	entry, _ := prices.Lookup(model.ID)
	estimate = endpoint.Estimate(model)
	estimate.Images = count
	if entry.Charges(pricing.InputPerMTok) {
		estimate.InputTokens = len(prompt) + 256
	}
	tokens = entry.Charges(pricing.OutputImageTokenPerMTok) || entry.Charges(pricing.OutputPerMTok) ||
		sent && (entry.Charges(pricing.InputImageTokenPerMTok) || entry.Charges(pricing.InputPerMTok))
	return estimate, tokens
}

func readImageEdit(c *gin.Context) (*modality.ImageEditRequest, error) {
	var image, mask endpoint.File
	form, err := endpoint.ReadForm(c,
		[]string{"model", "prompt", "n", "size", "response_format", "routing"},
		map[string]func(*multipart.Part) error{"image": image.Read, "mask": mask.Read},
	)
	if err != nil {
		return nil, err
	}
	// The content of a file is reliable. Its name and its type are often missing or
	// wrong, for example when a browser sends a canvas.
	req := &modality.ImageEditRequest{
		Model:          form["model"],
		Prompt:         form["prompt"],
		Image:          image.Data,
		ImageType:      http.DetectContentType(image.Data),
		Mask:           mask.Data,
		Size:           form["size"],
		ResponseFormat: form["response_format"],
	}
	if req.Routing, err = endpoint.ParseRouting(form["routing"]); err != nil {
		return nil, err
	}
	if n := strings.TrimSpace(form["n"]); n != "" {
		if req.N, err = strconv.Atoi(n); err != nil {
			return nil, apierror.InvalidRequest("invalid_n", "n", "Field 'n' must be an integer.")
		}
	}
	if err := validateImages(req.Model, req.Prompt, &req.N, &req.ResponseFormat); err != nil {
		return nil, err
	}
	if len(req.Image) == 0 {
		return nil, apierror.InvalidRequest("missing_image", "image", "Form field 'image' is required.")
	}
	switch req.ImageType {
	case "image/png", "image/jpeg", "image/webp":
	default:
		return nil, apierror.InvalidRequest("invalid_image_format", "image", "Field 'image' must be a PNG, JPEG, or WebP file.")
	}
	if len(req.Mask) > 0 && http.DetectContentType(req.Mask) != "image/png" {
		return nil, apierror.InvalidRequest("invalid_mask_format", "mask", "Field 'mask' must be a PNG file.")
	}
	return req, nil
}

// validateImages checks the fields that both image endpoints have and sets their
// defaults.
func validateImages(model, prompt string, n *int, responseFormat *string) error {
	if strings.TrimSpace(model) == "" {
		return apierror.InvalidRequest("missing_model", "model", "Field 'model' is required.")
	}
	if strings.TrimSpace(prompt) == "" {
		return apierror.InvalidRequest("missing_prompt", "prompt", "Field 'prompt' is required.")
	}
	*n = cmp.Or(*n, 1)
	if *n < 1 || *n > maxImagesPerRequest {
		return apierror.InvalidRequest("invalid_n", "n", "Field 'n' must be between 1 and 10.")
	}
	switch *responseFormat {
	case "":
		*responseFormat = "url"
	case "url", "b64_json":
	default:
		return apierror.InvalidRequest("invalid_response_format", "response_format", "Field 'response_format' must be 'url' or 'b64_json'.")
	}
	return nil
}
