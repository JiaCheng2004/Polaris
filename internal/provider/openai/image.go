package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/multipartstream"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

type ImageAdapter struct {
	client *Client
	model  string
}

func NewImageAdapter(client *Client, model string) *ImageAdapter {
	return &ImageAdapter{client: client, model: model}
}

type imageRequest struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	N              int    `json:"n,omitempty"`
	Size           string `json:"size,omitempty"`
	Quality        string `json:"quality,omitempty"`
	Style          string `json:"style,omitempty"`
	ResponseFormat string `json:"response_format,omitempty"`
}

type imageResponse struct {
	Created int64 `json:"created"`
	Data    []struct {
		URL           string `json:"url"`
		B64JSON       string `json:"b64_json"`
		RevisedPrompt string `json:"revised_prompt"`
	} `json:"data"`
	Usage *struct {
		Input        int `json:"input_tokens"`
		InputDetails struct {
			Images int `json:"image_tokens"`
		} `json:"input_tokens_details"`
		Output        int `json:"output_tokens"`
		OutputDetails struct {
			Text int `json:"text_tokens"`
		} `json:"output_tokens_details"`
		Total int `json:"total_tokens"`
	} `json:"usage"`
	Error *openaicompat.WireError `json:"error"`
}

func (a *ImageAdapter) Generate(ctx context.Context, req *modality.ImageRequest) (*modality.ImageResponse, error) {
	model := core.ProviderModelName(req.Model, a.model)
	var response imageResponse
	var images *modality.ImageResponse
	if err := a.client.JSONValidate(ctx, http.MethodPost, "/images/generations", imageRequest{
		Model:          model,
		Prompt:         req.Prompt,
		N:              req.N,
		Size:           req.Size,
		Quality:        req.Quality,
		Style:          req.Style,
		ResponseFormat: imageResponseFormat(model, req.ResponseFormat),
	}, &response, func() (err error) {
		images, err = response.canonical(req.ResponseFormat)
		return err
	}, transport.WithLongBody(), transport.WithRetryable()); err != nil {
		return nil, err
	}
	return images, nil
}

func (a *ImageAdapter) Edit(ctx context.Context, req *modality.ImageEditRequest) (*modality.ImageResponse, error) {
	model := core.ProviderModelName(req.Model, a.model)
	fields := []multipartstream.Field{
		{Name: "model", Value: model},
		{Name: "prompt", Value: req.Prompt},
		{Name: "size", Value: req.Size},
		{Name: "response_format", Value: imageResponseFormat(model, req.ResponseFormat)},
	}
	if req.N > 0 {
		fields = append(fields, multipartstream.Field{Name: "n", Value: strconv.Itoa(req.N)})
	}
	// OpenAI looks at the extension of a file's name.
	files := []multipartstream.File{
		{FieldName: "image", Filename: "image." + strings.TrimPrefix(req.ImageType, "image/"), MediaType: req.ImageType, Body: bytes.NewReader(req.Image)},
	}
	if len(req.Mask) > 0 {
		files = append(files, multipartstream.File{FieldName: "mask", Filename: "mask.png", MediaType: "image/png", Body: bytes.NewReader(req.Mask)})
	}
	body, contentType, err := multipartstream.Buffer(fields, files...)
	if err != nil {
		return nil, err
	}

	var response imageResponse
	var images *modality.ImageResponse
	if err := a.client.DoJSON(ctx, transport.Request{
		Method:      http.MethodPost,
		Path:        "/images/edits",
		Body:        body,
		ContentType: contentType,
		Streaming:   true,
		Retryable:   true,
	}, &response, func() (err error) {
		images, err = response.canonical(req.ResponseFormat)
		return err
	}); err != nil {
		return nil, err
	}
	return images, nil
}

// imageResponseFormat returns nothing for the GPT Image models, which always
// return the image inline and refuse the parameter.
func imageResponseFormat(model, requested string) string {
	if strings.HasPrefix(model, "gpt-image-") {
		return ""
	}
	return requested
}

func (r *imageResponse) canonical(requestedFormat string) (*modality.ImageResponse, error) {
	if r.Error != nil {
		return nil, r.Error.Reported("OpenAI")
	}
	if len(r.Data) == 0 {
		return nil, invalidResponse("returned an image response without images.")
	}
	response := &modality.ImageResponse{Created: r.Created, Data: make([]modality.ImageResultData, 0, len(r.Data))}
	if response.Created == 0 {
		response.Created = time.Now().Unix()
	}
	for _, image := range r.Data {
		inline := image.B64JSON != ""
		if inline {
			if _, err := base64.StdEncoding.DecodeString(image.B64JSON); err != nil {
				return nil, invalidResponse("returned invalid inline image data.")
			}
		}
		result := modality.ImageResultData{RevisedPrompt: image.RevisedPrompt}
		switch {
		case requestedFormat == "b64_json" && inline:
			result.B64JSON = image.B64JSON
		case requestedFormat != "b64_json" && image.URL != "":
			result.URL = image.URL
		case requestedFormat != "b64_json" && inline:
			result.URL = "data:image/png;base64," + image.B64JSON
		default:
			return nil, invalidResponse("returned an image response without the requested image data.")
		}
		response.Data = append(response.Data, result)
	}
	if usage := r.Usage; usage != nil {
		if min(usage.Input, usage.InputDetails.Images, usage.Output, usage.OutputDetails.Text, usage.Total) < 0 {
			return nil, invalidResponse("returned negative usage counters.")
		}
		response.Usage = modality.NewImageUsage(usage.Input, usage.InputDetails.Images,
			usage.Output, usage.Output-min(usage.OutputDetails.Text, usage.Output), usage.Total)
	}
	return response, nil
}
