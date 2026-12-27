package client

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
)

// ImageGenerationRequest says what the images should show. Models differ in the
// values of Size, Quality, and Style that they accept, and refuse options that
// they do not know.
type ImageGenerationRequest struct {
	Model           string          `json:"model"`
	Routing         *RoutingOptions `json:"routing,omitempty"`
	Prompt          string          `json:"prompt"`
	N               int             `json:"n,omitempty"`
	Size            string          `json:"size,omitempty"`
	Quality         string          `json:"quality,omitempty"`
	Style           string          `json:"style,omitempty"`
	ResponseFormat  string          `json:"response_format,omitempty"`  // url, b64_json
	ReferenceImages []string        `json:"reference_images,omitempty"` // addresses or data URIs
}

// ImageEditRequest says how to change an image, which is a PNG, JPEG, or WebP
// file. Mask is a PNG file whose transparent parts are to be changed.
type ImageEditRequest struct {
	Model            string
	Routing          *RoutingOptions
	Prompt           string
	Image            []byte
	ImageFilename    string
	ImageContentType string
	Mask             []byte
	MaskFilename     string
	MaskContentType  string
	N                int
	Size             string
	ResponseFormat   string // url, b64_json
}

// ImageResponse has the images that a model has made.
type ImageResponse struct {
	Created int64         `json:"created"`
	Data    []ImageResult `json:"data"`
	// Usage is set by models that are billed by tokens.
	Usage *ImageUsage `json:"usage,omitempty"`
}

// ImageResult is one image, as an address or as Base64.
type ImageResult struct {
	URL     string `json:"url,omitempty"`
	B64JSON string `json:"b64_json,omitempty"`
	// RevisedPrompt is the prompt that the model has really followed.
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

// ImageUsage has the token counts of a request for images.
type ImageUsage struct {
	InputTokens         int               `json:"input_tokens"`
	InputTokensDetails  ImageTokenDetails `json:"input_tokens_details"`
	OutputTokens        int               `json:"output_tokens"`
	OutputTokensDetails ImageTokenDetails `json:"output_tokens_details"`
	TotalTokens         int               `json:"total_tokens"`
}

// ImageTokenDetails says how many tokens are for text and how many for images.
type ImageTokenDetails struct {
	TextTokens  int `json:"text_tokens"`
	ImageTokens int `json:"image_tokens"`
}

// GenerateImage generates an image.
func (c *Client) GenerateImage(ctx context.Context, req *ImageGenerationRequest) (*ImageResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}

	var response ImageResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/images/generations", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// EditImage edits the image.
func (c *Client) EditImage(ctx context.Context, req *ImageEditRequest) (*ImageResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	form := newMultipartForm()
	form.field("model", req.Model)
	form.jsonField("routing", req.Routing)
	form.field("prompt", req.Prompt)
	if req.N > 0 {
		form.field("n", strconv.Itoa(req.N))
	}
	form.field("size", req.Size)
	form.field("response_format", req.ResponseFormat)
	form.file("image", firstNonEmpty(req.ImageFilename, "image.png"), req.ImageContentType, req.Image)
	if len(req.Mask) > 0 {
		form.file("mask", firstNonEmpty(req.MaskFilename, "mask.png"), req.MaskContentType, req.Mask)
	}

	resp, err := c.postForm(ctx, "/v1/images/edits", "application/json", form)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var response ImageResponse
	if err := c.decodeJSON(resp, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

func (c *Client) postForm(ctx context.Context, path string, accept string, form *multipartForm) (*http.Response, error) {
	body, err := form.finish()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, call{
		method: http.MethodPost, url: c.endpoint(path, nil), accept: accept,
		contentType: form.writer.FormDataContentType(), body: bytes.NewReader(body),
	})
}
