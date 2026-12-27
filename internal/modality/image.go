package modality

import "context"

type ImageAdapter interface {
	Generate(ctx context.Context, req *ImageRequest) (*ImageResponse, error)
	Edit(ctx context.Context, req *ImageEditRequest) (*ImageResponse, error)
}

type ImageRequest struct {
	Model           string          `json:"model"`
	Routing         *RoutingOptions `json:"routing,omitempty"`
	Prompt          string          `json:"prompt"`
	N               int             `json:"n,omitempty"`
	Size            string          `json:"size,omitempty"`
	Quality         string          `json:"quality,omitempty"`
	Style           string          `json:"style,omitempty"`
	ResponseFormat  string          `json:"response_format,omitempty"`
	ReferenceImages []string        `json:"reference_images,omitempty"`
}

type ImageEditRequest struct {
	Model          string          `json:"model"`
	Routing        *RoutingOptions `json:"routing,omitempty"`
	Prompt         string          `json:"prompt"`
	Image          []byte          `json:"-"`
	ImageType      string          `json:"-"` // image/png, image/jpeg, or image/webp
	Mask           []byte          `json:"-"` // a PNG, or nothing
	N              int             `json:"n,omitempty"`
	Size           string          `json:"size,omitempty"`
	ResponseFormat string          `json:"response_format,omitempty"`
}

type ImageResponse struct {
	Created int64             `json:"created"`
	Data    []ImageResultData `json:"data"`
	Usage   *ImageUsage       `json:"usage,omitempty"`
}

type ImageResultData struct {
	URL           string `json:"url,omitempty"`
	B64JSON       string `json:"b64_json,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

// ImageUsage counts the tokens of a request to a model that is billed by them. Text
// and images are counted apart, because they have different prices.
type ImageUsage struct {
	InputTokens         int              `json:"input_tokens"`
	InputTokensDetails  ImageTokenCounts `json:"input_tokens_details"`
	OutputTokens        int              `json:"output_tokens"`
	OutputTokensDetails ImageTokenCounts `json:"output_tokens_details"`
	TotalTokens         int              `json:"total_tokens"`
}

type ImageTokenCounts struct {
	TextTokens  int `json:"text_tokens"`
	ImageTokens int `json:"image_tokens"`
}

// NewImageUsage splits the counts of a provider. What it does not attribute to images
// is text.
func NewImageUsage(input, inputImages, output, outputImages, total int) *ImageUsage {
	inputImages, outputImages = min(inputImages, input), min(outputImages, output)
	return &ImageUsage{
		InputTokens:         input,
		InputTokensDetails:  ImageTokenCounts{TextTokens: input - inputImages, ImageTokens: inputImages},
		OutputTokens:        output,
		OutputTokensDetails: ImageTokenCounts{TextTokens: output - outputImages, ImageTokens: outputImages},
		TotalTokens:         max(total, input+output),
	}
}
