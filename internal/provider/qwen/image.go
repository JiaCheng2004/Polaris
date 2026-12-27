package qwen

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

type ImageAdapter struct {
	client      *Client
	model       string
	assetClient interface {
		Do(*http.Request) (*http.Response, error)
	}
}

const maxQwenImageBytes int64 = 25 << 20

type imageRequest struct {
	Model      string           `json:"model"`
	Input      imageInput       `json:"input"`
	Parameters *imageParameters `json:"parameters,omitempty"`
}

type imageInput struct {
	Messages []imageMessage `json:"messages"`
}

type imageMessage struct {
	Role    string             `json:"role"`
	Content []imageContentPart `json:"content"`
}

type imageContentPart struct {
	Text  string `json:"text,omitempty"`
	Image string `json:"image,omitempty"`
}

type imageParameters struct {
	N    int    `json:"n,omitempty"`
	Size string `json:"size,omitempty"`
}

type imageResponse struct {
	Output struct {
		Choices []struct {
			Message struct {
				Content []struct {
					Text  string `json:"text,omitempty"`
					Image string `json:"image,omitempty"`
				} `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	} `json:"output"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

func NewImageAdapter(client *Client, model string) *ImageAdapter {
	return &ImageAdapter{
		client:      client,
		model:       model,
		assetClient: transport.NewSSRFClient(config.FileSSRFConfig{}, 30*time.Second, nil),
	}
}

func (a *ImageAdapter) Generate(ctx context.Context, req *modality.ImageRequest) (*modality.ImageResponse, error) {
	maxImages := max(req.N, 1)
	attempts := 1
	if req.ResponseFormat == "b64_json" {
		attempts += maxImages
	}
	callCtx, release, err := execution.ReserveOutboundAttempts(ctx, attempts)
	if err != nil {
		return nil, apierror.ProviderTransportError(err, "Qwen")
	}
	defer release()
	content := []imageContentPart{{Text: req.Prompt}}
	references, err := referenceImageParts(req.ReferenceImages)
	if err != nil {
		return nil, err
	}
	content = append(content, references...)

	payload := imageRequest{
		Model: core.ProviderModelName(req.Model, a.model),
		Input: imageInput{
			Messages: []imageMessage{{
				Role:    "user",
				Content: content,
			}},
		},
		Parameters: imageParametersFromGenerate(req),
	}

	var response imageResponse
	if err := a.jsonValidate(callCtx, "/services/aigc/multimodal-generation/generation", payload, &response, func() error {
		return validateImageResponse(response, maxImages)
	}); err != nil {
		return nil, err
	}
	return a.translateImageResponse(callCtx, response, req.ResponseFormat, maxImages)
}

func (a *ImageAdapter) Edit(ctx context.Context, req *modality.ImageEditRequest) (*modality.ImageResponse, error) {
	maxImages := max(req.N, 1)
	attempts := 1
	if req.ResponseFormat == "b64_json" {
		attempts += maxImages
	}
	callCtx, release, err := execution.ReserveOutboundAttempts(ctx, attempts)
	if err != nil {
		return nil, apierror.ProviderTransportError(err, "Qwen")
	}
	defer release()
	content := []imageContentPart{
		{Image: dataURI(req.ImageType, req.Image)},
		{Text: req.Prompt},
	}
	if len(req.Mask) > 0 {
		content = append(content, imageContentPart{Image: dataURI("image/png", req.Mask)})
	}

	payload := imageRequest{
		Model: core.ProviderModelName(req.Model, a.model),
		Input: imageInput{
			Messages: []imageMessage{{
				Role:    "user",
				Content: content,
			}},
		},
		Parameters: imageParametersFromEdit(req),
	}

	var response imageResponse
	if err := a.jsonValidate(callCtx, "/services/aigc/multimodal-generation/generation", payload, &response, func() error {
		return validateImageResponse(response, maxImages)
	}); err != nil {
		return nil, err
	}
	return a.translateImageResponse(callCtx, response, req.ResponseFormat, maxImages)
}

func (a *ImageAdapter) jsonValidate(ctx context.Context, path string, body any, out any, validate func() error) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal qwen image request: %w", err)
	}

	resp, err := a.do(ctx, path, payload)
	if err != nil {
		return err
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= http.StatusBadRequest {
		return a.client.ResponseError(resp)
	}
	if err := transport.DecodeJSONResponse(resp.Body, resp.ContentLength, 0, out, "Qwen"); err != nil {
		return err
	}
	return transport.ValidateResponse(resp.Body, validate)
}

// do routes the image request (which targets a different base URL than the chat
// endpoint) through the shared transport core: Bearer auth, the provider's
// configured retry policy, attempt accounting, and response-health
// attribution. The absolute URL is passed verbatim.
func (a *ImageAdapter) do(ctx context.Context, path string, payload []byte) (*http.Response, error) {
	return a.client.Do(ctx, transport.Request{
		Method:      http.MethodPost,
		Path:        imageAPIBaseURL(a.client.BaseURL()) + path,
		Body:        payload,
		ContentType: "application/json",
		Accept:      "application/json",
		Streaming:   true,
	})
}

func (a *ImageAdapter) translateImageResponse(ctx context.Context, response imageResponse, requestedFormat string, maxImages int) (*modality.ImageResponse, error) {
	if err := validateImageResponse(response, maxImages); err != nil {
		return nil, err
	}

	var items []modality.ImageResultData
	for _, choice := range response.Output.Choices {
		revisedPrompt := ""
		for _, content := range choice.Message.Content {
			if strings.TrimSpace(content.Text) != "" && revisedPrompt == "" {
				revisedPrompt = content.Text
				continue
			}
			if strings.TrimSpace(content.Image) == "" {
				continue
			}
			item := modality.ImageResultData{RevisedPrompt: revisedPrompt}
			if requestedFormat == "b64_json" {
				b64, err := a.fetchImageAsBase64(ctx, content.Image)
				if err != nil {
					return nil, err
				}
				item.B64JSON = b64
			} else {
				item.URL = content.Image
			}
			items = append(items, item)
		}
	}
	return &modality.ImageResponse{
		Created: time.Now().Unix(),
		Data:    items,
	}, nil
}

func validateImageResponse(response imageResponse, maxImages int) error {
	imageCount := 0
	for _, choice := range response.Output.Choices {
		for _, content := range choice.Message.Content {
			if strings.TrimSpace(content.Image) != "" {
				imageCount++
			}
		}
	}
	if imageCount > maxImages {
		return apierror.InvalidResponse("Qwen returned more images than requested.")
	}
	if imageCount == 0 {
		return apierror.InvalidResponse("Qwen returned an image response without image data.")
	}
	return nil
}

func (a *ImageAdapter) fetchImageAsBase64(ctx context.Context, imageURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return "", fmt.Errorf("build qwen image fetch request: %w", err)
	}
	resp, err := a.assetClient.Do(req)
	if err != nil {
		return "", apierror.ProviderTransportError(err, "Qwen")
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode >= http.StatusBadRequest {
		return "", apierror.InvalidResponse("Qwen image download failed.")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxQwenImageBytes+1))
	if err != nil {
		responseErr := apierror.InvalidResponse("Qwen image download failed.")
		transport.MarkProviderResponseFailure(resp.Body, responseErr)
		return "", responseErr
	}
	if int64(len(data)) > maxQwenImageBytes {
		responseErr := transport.ResponseTooLargeError("Qwen", "image download", maxQwenImageBytes)
		transport.MarkProviderResponseFailure(resp.Body, responseErr)
		return "", responseErr
	}
	if contentType := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type"))); contentType != "" && !strings.HasPrefix(contentType, "image/") {
		responseErr := apierror.InvalidResponse("Qwen image download returned a non-image content type.")
		transport.MarkProviderResponseFailure(resp.Body, responseErr)
		return "", responseErr
	}
	return base64.StdEncoding.EncodeToString(data), nil
}

func imageParametersFromGenerate(req *modality.ImageRequest) *imageParameters {
	params := &imageParameters{}
	if req.N > 0 {
		params.N = req.N
	}
	if strings.TrimSpace(req.Size) != "" {
		params.Size = strings.ReplaceAll(req.Size, "x", "*")
	}
	if params.N == 0 && params.Size == "" {
		return nil
	}
	return params
}

func imageParametersFromEdit(req *modality.ImageEditRequest) *imageParameters {
	params := &imageParameters{}
	if req.N > 0 {
		params.N = req.N
	}
	if strings.TrimSpace(req.Size) != "" {
		params.Size = strings.ReplaceAll(req.Size, "x", "*")
	}
	if params.N == 0 && params.Size == "" {
		return nil
	}
	return params
}

func imageAPIBaseURL(baseURL string) string {
	trimmed := strings.TrimRight(baseURL, "/")
	switch {
	case strings.HasSuffix(trimmed, "/compatible-mode/v1"):
		return strings.TrimSuffix(trimmed, "/compatible-mode/v1") + "/api/v1"
	case strings.HasSuffix(trimmed, "/compatible-mode"):
		return strings.TrimSuffix(trimmed, "/compatible-mode") + "/api/v1"
	default:
		return trimmed
	}
}

func referenceImageParts(values []string) ([]imageContentPart, error) {
	parts := make([]imageContentPart, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return nil, apierror.InvalidRequest("invalid_reference_image", "reference_images", "Reference images must not be empty.")
		}
		if !strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "https://") && !strings.HasPrefix(value, "data:") {
			value = "data:image/png;base64," + value
		}
		parts = append(parts, imageContentPart{Image: value})
	}
	return parts, nil
}

func dataURI(contentType string, data []byte) string {
	mimeType := strings.TrimSpace(contentType)
	if mimeType == "" {
		mimeType = "image/png"
	}
	return fmt.Sprintf("data:%s;base64,%s", mimeType, base64.StdEncoding.EncodeToString(data))
}
