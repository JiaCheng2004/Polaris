package google

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// maxMaskPixels bounds the memory that decoding a mask takes. A small file can
// describe a huge image.
const maxMaskPixels = 4096 * 4096

// ImageAdapter serves one model that answers with images.
type ImageAdapter struct {
	client *Client
	model  string
}

func NewImageAdapter(client *Client, model string) *ImageAdapter {
	return &ImageAdapter{client: client, model: model}
}

type imageConfig struct {
	AspectRatio string `json:"aspectRatio,omitempty"`
	Size        string `json:"imageSize,omitempty"`
}

// imageMetadata says what an image is for in a request that edits another one.
type imageMetadata struct {
	ReferenceType string `json:"referenceType"`
}

func (a *ImageAdapter) Generate(ctx context.Context, req *modality.ImageRequest) (*modality.ImageResponse, error) {
	switch {
	case req.Quality != "" && req.Quality != "auto" && req.Quality != "standard":
		return nil, apierror.InvalidRequest("quality_not_supported", "quality", "Google image models have no quality setting.")
	case req.Style != "":
		return nil, apierror.InvalidRequest("style_not_supported", "style", "Google image models have no style setting. Describe the style in the prompt.")
	}
	parts := []part{{Text: req.Prompt}}
	for _, reference := range req.ReferenceImages {
		added, err := imagePart(reference, "reference_images")
		if err != nil {
			return nil, err
		}
		parts = append(parts, added)
	}
	return a.generate(ctx, req.Model, parts, req.N, req.Size, req.ResponseFormat)
}

func (a *ImageAdapter) Edit(ctx context.Context, req *modality.ImageEditRequest) (*modality.ImageResponse, error) {
	parts := []part{
		{Text: req.Prompt},
		{InlineData: &inlineData{MediaType: req.ImageType, Data: base64.StdEncoding.EncodeToString(req.Image)}},
	}
	if len(req.Mask) > 0 {
		mask, err := convertMask(req.Mask)
		if err != nil {
			return nil, err
		}
		parts[1].ImageMetadata = &imageMetadata{ReferenceType: "BASE_IMAGE"}
		parts = append(parts, part{
			InlineData:    &inlineData{MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(mask)},
			ImageMetadata: &imageMetadata{ReferenceType: "MASK"},
		})
	}
	return a.generate(ctx, req.Model, parts, req.N, req.Size, req.ResponseFormat)
}

func (a *ImageAdapter) generate(ctx context.Context, requestModel string, parts []part, count int, size, format string) (*modality.ImageResponse, error) {
	if count > 1 {
		return nil, apierror.InvalidRequest("n_not_supported", "n", "Google image models return one image per request.")
	}
	shape, err := newImageConfig(size)
	if err != nil {
		return nil, err
	}
	payload := generateRequest{
		Contents:         []content{{Role: "user", Parts: parts}},
		GenerationConfig: generationConfig{Modalities: []string{"TEXT", "IMAGE"}, Image: shape},
	}
	model := core.ProviderModelName(requestModel, a.model)
	var response generateResponse
	if err := a.client.JSONValidate(ctx, http.MethodPost, methodPath(model, "generateContent"), payload, &response, response.validateImages, transport.WithLongBody()); err != nil {
		return nil, err
	}
	return response.images(format)
}

func (r *generateResponse) validateImages() error {
	for _, piece := range r.answer().Content.Parts {
		if piece.InlineData == nil {
			continue
		}
		if _, err := base64.StdEncoding.DecodeString(piece.InlineData.Data); err != nil {
			return apierror.InvalidResponse(providerName + " returned malformed image data.")
		}
	}
	return nil
}

// images returns the generated images. That there is none says something about
// the prompt and nothing about the health of the provider.
func (r *generateResponse) images(format string) (*modality.ImageResponse, error) {
	usage, err := r.Usage.forImages()
	if err != nil {
		return nil, err
	}
	response := &modality.ImageResponse{Created: time.Now().Unix(), Usage: usage}
	answer := r.answer()
	var commentary string
	for _, piece := range answer.Content.Parts {
		if piece.Thought {
			continue
		}
		commentary = core.FirstNonEmpty(commentary, piece.Text)
		if piece.InlineData == nil {
			continue
		}
		result := modality.ImageResultData{RevisedPrompt: commentary}
		if format == "b64_json" {
			result.B64JSON = piece.InlineData.Data
		} else {
			result.URL = "data:" + core.FirstNonEmpty(piece.InlineData.MediaType, "image/png") + ";base64," + piece.InlineData.Data
		}
		response.Data = append(response.Data, result)
	}
	switch {
	case len(response.Data) > 0:
		return response, nil
	case refused(answer.FinishReason):
		return nil, apierror.InvalidRequest("content_filter", "prompt", "Google refused to generate an image for this prompt.")
	default:
		failed := generationFailed(answer.FinishReason)
		failed.Message = providerName + " did not generate an image for this prompt."
		return nil, failed
	}
}

// aspectRatios are the shapes in which the API returns images.
var aspectRatios = map[string]float64{
	"1:1": 1, "2:3": 2. / 3, "3:2": 3. / 2, "3:4": 3. / 4, "4:3": 4. / 3, "4:5": 4. / 5, "5:4": 5. / 4,
	"9:16": 9. / 16, "16:9": 16. / 9, "21:9": 21. / 9, "1:4": 1. / 4, "4:1": 4, "1:8": 1. / 8, "8:1": 8,
}

// newImageConfig translates a size such as 1536x1024. Google offers a choice of
// aspect ratios and of resolutions, not of dimensions, so this selects the
// nearest ones. It refuses a shape that no aspect ratio comes close to.
func newImageConfig(size string) (*imageConfig, error) {
	size = strings.ToLower(strings.TrimSpace(size))
	if size == "" || size == "auto" {
		return nil, nil
	}
	if _, known := aspectRatios[size]; known {
		return &imageConfig{AspectRatio: size}, nil
	}
	first, second, _ := strings.Cut(size, "x")
	width, widthErr := strconv.ParseUint(first, 10, 16)
	height, heightErr := strconv.ParseUint(second, 10, 16)
	if widthErr == nil && heightErr == nil {
		for name, ratio := range aspectRatios {
			if deviation := float64(width) / float64(height) / ratio; deviation > 0.97 && deviation < 1.03 {
				return &imageConfig{AspectRatio: name, Size: resolution(float64(width * height))}, nil
			}
		}
	}
	return nil, apierror.InvalidRequest("unsupported_image_size", "size",
		"Google image models need a size with an aspect ratio of 1:1, 2:3, 3:2, 3:4, 4:3, 4:5, 5:4, 9:16, 16:9, 21:9, 1:4, 4:1, 1:8, or 8:1.")
}

// resolution returns the name of the resolution that comes closest to a number
// of pixels. It returns nothing for the default of 1K, because some models take
// no value at all.
func resolution(pixels float64) string {
	switch doublings := math.Round(math.Log2(math.Sqrt(pixels) / 1024)); {
	case doublings < 0:
		return "512"
	case doublings == 0:
		return ""
	default:
		return strconv.Itoa(1<<int(doublings)) + "K"
	}
}

// convertMask translates a mask from OpenAI's convention, in which transparent
// pixels mark the area to edit, to Google's, in which white pixels do.
func convertMask(encoded []byte) ([]byte, error) {
	header, err := png.DecodeConfig(bytes.NewReader(encoded))
	if err != nil {
		return nil, apierror.InvalidRequest("invalid_mask", "mask", "The mask is not a valid PNG image.")
	}
	if header.Width*header.Height > maxMaskPixels {
		return nil, apierror.InvalidRequest("invalid_mask", "mask", "The mask is larger than 4096x4096 pixels.")
	}
	source, err := png.Decode(bytes.NewReader(encoded))
	if err != nil {
		return nil, apierror.InvalidRequest("invalid_mask", "mask", "The mask is not a valid PNG image.")
	}
	area := source.Bounds()
	mask := image.NewGray(area)
	marked := false
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			if _, _, _, alpha := source.At(x, y).RGBA(); alpha == 0 {
				mask.SetGray(x, y, color.Gray{Y: math.MaxUint8})
				marked = true
			}
		}
	}
	if !marked {
		return nil, apierror.InvalidRequest("invalid_mask", "mask", "The mask has no transparent pixels, which would mark the area to edit.")
	}
	var converted bytes.Buffer
	if err := png.Encode(&converted, mask); err != nil {
		return nil, err
	}
	return converted.Bytes(), nil
}
