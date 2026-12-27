package ollama

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/remotemedia"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

const (
	maxImageBytes int64 = 20 << 20
	imageField          = "messages.content.image_url.url"
)

type chatRequest struct {
	Model    string          `json:"model"`
	Messages []message       `json:"messages"`
	Tools    []tool          `json:"tools,omitempty"`
	Format   json.RawMessage `json:"format,omitempty"`
	Options  options         `json:"options,omitzero"`
	Think    any             `json:"think,omitempty"` // a level, or true
	Stream   bool            `json:"stream"`
	// Truncate and Shift stay false. Ollama would otherwise drop the oldest messages of a
	// conversation that does not fit the context window, or no longer fits while it
	// answers, without telling anybody.
	Truncate bool `json:"truncate"`
	Shift    bool `json:"shift"`
}

type message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Images     []string   `json:"images,omitempty"` // base64
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolName   string     `json:"tool_name,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type toolCall struct {
	ID       string           `json:"id,omitempty"`
	Function toolCallFunction `json:"function"`
}

type toolCallFunction struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type tool struct {
	Type     string       `json:"type"`
	Function toolFunction `json:"function"`
}

type toolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type options struct {
	MaxTokens   int      `json:"num_predict,omitempty"`
	Temperature *float64 `json:"temperature,omitempty"`
	TopP        *float64 `json:"top_p,omitempty"`
	Stop        []string `json:"stop,omitempty"`
}

func (a *ChatAdapter) translateRequest(ctx context.Context, req *modality.ChatRequest, stream bool) (*chatRequest, error) {
	payload := &chatRequest{
		Model:   core.ProviderModelName(req.Model, a.model),
		Options: options{MaxTokens: req.MaxTokens, Temperature: req.Temperature, TopP: req.TopP, Stop: req.Stop},
		Think:   thinking(req.Reasoning),
		Stream:  stream,
	}
	var err error
	if payload.Tools, err = translateTools(req); err != nil {
		return nil, err
	}
	if payload.Format, err = translateFormat(req.ResponseFormat); err != nil {
		return nil, err
	}
	toolNames := map[string]string{}
	images := remotemedia.NewImages(a.media, maxImageBytes)
	for _, source := range req.Messages {
		translated, err := translateMessage(ctx, images, source)
		if err != nil {
			return nil, err
		}
		for _, call := range source.ToolCalls {
			toolNames[call.ID] = call.Function.Name
		}
		if source.Role == "tool" {
			translated.ToolCallID = source.ToolCallID
			translated.ToolName = core.FirstNonEmpty(toolNames[source.ToolCallID], source.Name)
		}
		payload.Messages = append(payload.Messages, translated)
	}
	return payload, nil
}

func translateMessage(ctx context.Context, images *remotemedia.Images, source modality.ChatMessage) (message, error) {
	translated := message{Role: source.Role}
	if source.Content.Text != nil {
		translated.Content = *source.Content.Text
	}
	var text []string
	for _, part := range source.Content.Parts {
		switch part.Type {
		case "text":
			text = append(text, part.Text)
		case "image_url":
			if part.ImageURL == nil {
				return message{}, apierror.InvalidRequest("invalid_image", "messages.content.image_url", "Image content must include image_url.")
			}
			_, encoded, err := images.Load(ctx, strings.TrimSpace(part.ImageURL.URL), imageField)
			if err != nil {
				return message{}, err
			}
			translated.Images = append(translated.Images, encoded)
		default:
			return message{}, apierror.InvalidRequest("invalid_content_part", "messages.content.type", "Ollama models accept only text and images.")
		}
	}
	if len(text) > 0 {
		translated.Content = strings.Join(text, "\n")
	}
	for _, call := range source.ToolCalls {
		translated.ToolCalls = append(translated.ToolCalls, toolCall{ID: call.ID, Function: toolCallFunction{
			Name:      call.Function.Name,
			Arguments: chattools.ArgumentsObject(call.Function.Arguments),
		}})
	}
	return translated, nil
}

func translateTools(req *modality.ChatRequest) ([]tool, error) {
	choice, err := chattools.ParseChoice(req.ToolChoice)
	if err != nil {
		return nil, err
	}
	if choice.Forced() {
		return nil, apierror.InvalidRequest("tool_choice_not_supported", "tool_choice", "Ollama has no setting that forces a tool call.")
	}
	if err := chattools.RefuseStrict(providerName, req.Tools); err != nil {
		return nil, err
	}
	var tools []tool
	for _, definition := range req.Tools {
		if definition.Type == "hosted" {
			return nil, chattools.UnsupportedHostedTool(providerName, definition)
		}
		tools = append(tools, tool{Type: "function", Function: toolFunction{
			Name:        definition.Function.Name,
			Description: definition.Function.Description,
			Parameters:  chattools.Parameters(definition.Function.Parameters),
		}})
	}
	if choice.Mode == chattools.ChoiceNone {
		return nil, nil // a model cannot call a tool that it does not know
	}
	return tools, nil
}

func translateFormat(format *modality.ResponseFormat) (json.RawMessage, error) {
	if format == nil {
		return nil, nil
	}
	switch format.Type {
	case "", "text":
		return nil, nil
	case "json_object":
		return json.RawMessage(`"json"`), nil
	case "json_schema":
		if format.JSONSchema == nil || len(format.JSONSchema.Schema) == 0 {
			return nil, apierror.InvalidRequest("missing_json_schema", "response_format", "json_schema response formats must include json_schema.schema.")
		}
		return format.JSONSchema.Schema, nil
	default:
		return nil, apierror.InvalidRequest("invalid_response_format", "response_format", "Unsupported response_format type.")
	}
}

// thinking translates the requested effort to one of the three levels that models
// such as gpt-oss have. Ollama would silently use the model's default for any other.
// A token budget cannot be enforced, so it only turns thinking on.
func thinking(requested *modality.ReasoningOptions) any {
	switch effort := modality.NearestEffort(modality.ReasoningEffort(requested), []string{"low", "medium", "high"}); {
	case requested == nil:
		return nil
	case effort == modality.NoReasoning:
		return false
	case effort != "":
		return effort
	default:
		return true
	}
}
