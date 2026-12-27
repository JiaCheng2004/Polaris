package bedrock

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/remotemedia"
)

const (
	maxImageBytes int64 = 4 << 20
	imageField          = "messages.content.image_url.url"
)

type converseRequest struct {
	Messages        []message        `json:"messages,omitempty"`
	System          []textBlock      `json:"system,omitempty"`
	InferenceConfig *inferenceConfig `json:"inferenceConfig,omitempty"`
	ToolConfig      *toolConfig      `json:"toolConfig,omitempty"`
	OutputConfig    *outputConfig    `json:"outputConfig,omitempty"`
}

type message struct {
	Role    string         `json:"role"`
	Content []contentBlock `json:"content"`
}

type textBlock struct {
	Text string `json:"text"`
}

// contentBlock has exactly one member. The API rejects empty text, so a block
// without any is never sent.
type contentBlock struct {
	Text       string      `json:"text,omitempty"`
	Image      *image      `json:"image,omitempty"`
	ToolUse    *toolUse    `json:"toolUse,omitempty"`
	ToolResult *toolResult `json:"toolResult,omitempty"`
}

type image struct {
	Format string      `json:"format"`
	Source imageSource `json:"source"`
}

type imageSource struct {
	Bytes string `json:"bytes"` // base64
}

type toolUse struct {
	ToolUseID string          `json:"toolUseId"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
}

type toolResult struct {
	ToolUseID string              `json:"toolUseId"`
	Content   []toolResultContent `json:"content"`
}

type toolResultContent struct {
	Text string          `json:"text,omitempty"`
	JSON json.RawMessage `json:"json,omitempty"`
}

type inferenceConfig struct {
	MaxTokens     int      `json:"maxTokens,omitempty"`
	Temperature   *float64 `json:"temperature,omitempty"`
	TopP          *float64 `json:"topP,omitempty"`
	StopSequences []string `json:"stopSequences,omitempty"`
}

type toolConfig struct {
	Tools      []tool      `json:"tools"`
	ToolChoice *toolChoice `json:"toolChoice,omitempty"`
}

type tool struct {
	ToolSpec toolSpec `json:"toolSpec"`
}

type toolSpec struct {
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	InputSchema inputSchema `json:"inputSchema"`
	Strict      bool        `json:"strict,omitempty"`
}

type inputSchema struct {
	JSON json.RawMessage `json:"json"`
}

// toolChoice has exactly one member.
type toolChoice struct {
	Auto *struct{}  `json:"auto,omitempty"`
	Any  *struct{}  `json:"any,omitempty"`
	Tool *namedTool `json:"tool,omitempty"`
}

type namedTool struct {
	Name string `json:"name"`
}

type outputConfig struct {
	TextFormat textFormat `json:"textFormat"`
}

type textFormat struct {
	Type      string          `json:"type"`
	Structure outputStructure `json:"structure"`
}

type outputStructure struct {
	JSONSchema jsonSchema `json:"jsonSchema"`
}

type jsonSchema struct {
	Schema      string `json:"schema"` // the JSON text
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

func (a *ChatAdapter) translateRequest(ctx context.Context, req *modality.ChatRequest) (*converseRequest, error) {
	if req.Reasoning != nil {
		return nil, apierror.InvalidRequest("reasoning_not_supported", "reasoning", "Reasoning settings are not supported for models on Amazon Bedrock.")
	}
	output, err := translateFormat(req.ResponseFormat)
	if err != nil {
		return nil, err
	}
	payload := &converseRequest{OutputConfig: output}
	if req.MaxTokens > 0 || req.Temperature != nil || req.TopP != nil || len(req.Stop) > 0 {
		payload.InferenceConfig = &inferenceConfig{
			MaxTokens:     req.MaxTokens,
			Temperature:   req.Temperature,
			TopP:          req.TopP,
			StopSequences: req.Stop,
		}
	}
	images := remotemedia.NewImages(a.media, maxImageBytes)
	for _, source := range req.Messages {
		if err := payload.addMessage(ctx, images, source); err != nil {
			return nil, err
		}
	}
	tools, err := translateTools(req)
	payload.ToolConfig = tools
	return payload, err
}

func (r *converseRequest) addMessage(ctx context.Context, images *remotemedia.Images, source modality.ChatMessage) error {
	translated := message{Role: "user"}
	switch source.Role {
	case "system":
		text, err := chattools.PlainText(source.Content)
		if err == nil && strings.TrimSpace(text) != "" {
			r.System = append(r.System, textBlock{Text: text})
		}
		return err
	case "user", "assistant":
		translated.Role = source.Role
		blocks, err := contentBlocks(ctx, images, source.Content)
		if err != nil {
			return err
		}
		for _, call := range source.ToolCalls {
			blocks = append(blocks, contentBlock{ToolUse: &toolUse{
				ToolUseID: chattools.PortableCallID(call.ID),
				Name:      call.Function.Name,
				Input:     chattools.ArgumentsObject(call.Function.Arguments),
			}})
		}
		translated.Content = blocks
	case "tool":
		text, err := chattools.PlainText(source.Content)
		if err != nil {
			return err
		}
		translated.Content = []contentBlock{{ToolResult: &toolResult{
			ToolUseID: chattools.PortableCallID(source.ToolCallID),
			Content:   []toolResultContent{resultContent(text)},
		}}}
	default:
		return apierror.InvalidRequest("invalid_role", "messages.role", "Unsupported message role.")
	}
	if len(translated.Content) == 0 {
		return nil
	}
	// Turns have to alternate, and the results of parallel calls share one.
	if last := len(r.Messages) - 1; last >= 0 && r.Messages[last].Role == translated.Role {
		r.Messages[last].Content = append(r.Messages[last].Content, translated.Content...)
		return nil
	}
	r.Messages = append(r.Messages, translated)
	return nil
}

// resultContent sends an object as it is, so that large numbers keep their
// value. The API has no way to send a result without content.
func resultContent(text string) toolResultContent {
	trimmed := bytes.TrimSpace([]byte(text))
	switch {
	case len(trimmed) == 0:
		return toolResultContent{JSON: json.RawMessage(`{}`)}
	case trimmed[0] == '{' && json.Valid(trimmed):
		return toolResultContent{JSON: trimmed}
	}
	return toolResultContent{Text: text}
}

func contentBlocks(ctx context.Context, images *remotemedia.Images, content modality.MessageContent) ([]contentBlock, error) {
	parts := content.Parts
	if content.Text != nil {
		parts = []modality.ContentPart{{Type: "text", Text: *content.Text}}
	}
	var blocks []contentBlock
	for _, part := range parts {
		switch part.Type {
		case "text":
			if strings.TrimSpace(part.Text) != "" {
				blocks = append(blocks, contentBlock{Text: part.Text})
			}
		case "image_url":
			if part.ImageURL == nil {
				return nil, apierror.InvalidRequest("invalid_image", "messages.content.image_url", "Image content must include image_url.")
			}
			translated, err := translateImage(ctx, images, strings.TrimSpace(part.ImageURL.URL))
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, contentBlock{Image: translated})
		default:
			return nil, apierror.InvalidRequest("invalid_content_part", "messages.content.type", "Amazon Bedrock models accept only text and images.")
		}
	}
	return blocks, nil
}

func translateImage(ctx context.Context, images *remotemedia.Images, location string) (*image, error) {
	if !slices.Contains([]string{"data", "http", "https"}, remotemedia.Scheme(location)) {
		return nil, apierror.InvalidRequest("invalid_image", imageField, "Images must be data URIs or HTTP URLs.")
	}
	mediaType, content, err := images.Load(ctx, location, imageField)
	if err != nil {
		return nil, err
	}
	format := strings.TrimPrefix(strings.ToLower(mediaType), "image/")
	if format == "jpg" {
		format = "jpeg"
	}
	if !slices.Contains([]string{"png", "jpeg", "gif", "webp"}, format) {
		return nil, apierror.InvalidRequest("unsupported_image_format", imageField, "Amazon Bedrock accepts PNG, JPEG, GIF, and WebP images.")
	}
	return &image{Format: format, Source: imageSource{Bytes: content}}, nil
}

func translateFormat(format *modality.ResponseFormat) (*outputConfig, error) {
	if format == nil || format.Type == "" || format.Type == "text" {
		return nil, nil
	}
	if format.Type != "json_schema" || format.JSONSchema == nil || len(format.JSONSchema.Schema) == 0 {
		return nil, apierror.InvalidRequest("response_format_not_supported", "response_format", "Models on Amazon Bedrock produce JSON only against a schema; use response_format json_schema.")
	}
	return &outputConfig{TextFormat: textFormat{Type: "json_schema", Structure: outputStructure{JSONSchema: jsonSchema{
		Schema:      string(format.JSONSchema.Schema),
		Name:        format.JSONSchema.Name,
		Description: format.JSONSchema.Description,
	}}}}, nil
}

func translateTools(req *modality.ChatRequest) (*toolConfig, error) {
	choice, err := chattools.ParseChoice(req.ToolChoice)
	if err != nil || len(req.Tools) == 0 {
		return nil, err
	}
	translated := &toolConfig{}
	for _, definition := range req.Tools {
		if definition.Type == "hosted" {
			return nil, chattools.UnsupportedHostedTool(providerName, definition)
		}
		translated.Tools = append(translated.Tools, tool{ToolSpec: toolSpec{
			Name:        definition.Function.Name,
			Description: definition.Function.Description,
			InputSchema: inputSchema{JSON: chattools.Parameters(definition.Function.Parameters)},
			Strict:      definition.Function.Strict,
		}})
	}
	switch choice.Mode {
	case chattools.ChoiceAuto:
		translated.ToolChoice = &toolChoice{Auto: &struct{}{}}
	case chattools.ChoiceRequired:
		translated.ToolChoice = &toolChoice{Any: &struct{}{}}
	case chattools.ChoiceNamed:
		translated.ToolChoice = &toolChoice{Tool: &namedTool{Name: choice.Name}}
	case chattools.ChoiceNone:
		// The only way to forbid tool use is to leave the tools out. The API does
		// not accept that once the conversation contains calls.
		if slices.ContainsFunc(req.Messages, func(source modality.ChatMessage) bool {
			return source.Role == "tool" || len(source.ToolCalls) > 0
		}) {
			return nil, apierror.InvalidRequest("tool_choice_not_supported", "tool_choice", "Amazon Bedrock cannot forbid tool use in a conversation that already contains tool calls.")
		}
		return nil, nil
	}
	return translated, nil
}
