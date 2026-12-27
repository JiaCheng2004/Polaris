package openaicompat

import (
	"encoding/json"
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

// ChatRequest is the body of a chat completion request.
type ChatRequest struct {
	Model               string                   `json:"model"`
	Messages            []Message                `json:"messages"`
	Temperature         *float64                 `json:"temperature,omitempty"`
	TopP                *float64                 `json:"top_p,omitempty"`
	MaxTokens           int                      `json:"max_tokens,omitempty"`
	MaxCompletionTokens int                      `json:"max_completion_tokens,omitempty"`
	Stream              bool                     `json:"stream,omitempty"`
	StreamOptions       *StreamOptions           `json:"stream_options,omitempty"`
	Tools               []Tool                   `json:"tools,omitempty"`
	ToolChoice          json.RawMessage          `json:"tool_choice,omitempty"`
	ResponseFormat      *modality.ResponseFormat `json:"response_format,omitempty"`
	Stop                []string                 `json:"stop,omitempty"`
	ReasoningEffort     string                   `json:"reasoning_effort,omitempty"`
	User                string                   `json:"user,omitempty"`
}

// StreamOptions asks for the trailing usage chunk. Most providers stream no
// token counts without it, and the gateway could not settle the actual cost.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type Message struct {
	Role       string              `json:"role"`
	Content    Content             `json:"content"`
	Name       string              `json:"name,omitempty"`
	ToolCallID string              `json:"tool_call_id,omitempty"`
	ToolCalls  []modality.ToolCall `json:"tool_calls,omitempty"`
}

// Content is text or a list of parts. It is null in an assistant message that
// only calls tools.
type Content struct {
	Text  *string
	Parts []ContentPart
}

func (c Content) MarshalJSON() ([]byte, error) {
	if c.Text != nil {
		return json.Marshal(*c.Text)
	}
	return json.Marshal(c.Parts)
}

type ContentPart struct {
	Type       string                   `json:"type"`
	Text       *string                  `json:"text,omitempty"`
	ImageURL   *modality.ImageURLPart   `json:"image_url,omitempty"`
	InputAudio *modality.InputAudioPart `json:"input_audio,omitempty"`
	File       *File                    `json:"file,omitempty"`
}

// File is either a file the provider already stores or an inline data URI.
type File struct {
	FileID   string `json:"file_id,omitempty"`
	Filename string `json:"filename,omitempty"`
	FileData string `json:"file_data,omitempty"`
}

type Tool struct {
	Type     string                      `json:"type"`
	Function modality.FunctionDefinition `json:"function"`
}

// NewChatRequest translates req for the provider's own model name. The result
// shares no slice with req, which the gateway reuses for its next target.
func NewChatRequest(providerName string, req *modality.ChatRequest, model string, stream bool) (*ChatRequest, error) {
	request := &ChatRequest{
		Model:           model,
		Messages:        make([]Message, len(req.Messages)),
		Temperature:     req.Temperature,
		TopP:            req.TopP,
		MaxTokens:       req.MaxTokens,
		Stream:          stream,
		ToolChoice:      req.ToolChoice,
		ResponseFormat:  req.ResponseFormat,
		Stop:            slices.Clone(req.Stop),
		ReasoningEffort: reasoningEffort(req.Reasoning),
		User:            req.Metadata["user_id"],
	}
	if stream {
		request.StreamOptions = &StreamOptions{IncludeUsage: true}
	}
	for index, message := range req.Messages {
		content, err := translateContent(providerName, message.Content)
		if err != nil {
			return nil, err
		}
		// State that another provider attached to a call means nothing here, and
		// some providers refuse fields they do not know.
		calls := slices.Clone(message.ToolCalls)
		for call := range calls {
			calls[call].ExtraContent = nil
		}
		request.Messages[index] = Message{
			Role:       message.Role,
			Content:    content,
			Name:       message.Name,
			ToolCallID: message.ToolCallID,
			ToolCalls:  calls,
		}
	}
	for _, tool := range req.Tools {
		if tool.Hosted != nil || tool.Type == "hosted" {
			// Chat completions run no tools themselves, on any of these providers.
			return nil, chattools.UnsupportedHostedTool(providerName, tool)
		}
		function := tool.Function
		function.Parameters = chattools.Parameters(function.Parameters)
		request.Tools = append(request.Tools, Tool{Type: "function", Function: function})
	}
	return request, nil
}

// reasoningEffort approximates a thinking budget by one of the three levels that
// every reasoning model behind this API knows. The API has no token budgets.
func reasoningEffort(options *modality.ReasoningOptions) string {
	effort := modality.ReasoningEffort(options)
	switch {
	case effort != "" || options == nil || options.BudgetTokens <= 0:
		return effort
	case options.BudgetTokens < 4096:
		return "low"
	case options.BudgetTokens < 8192:
		return "medium"
	default:
		return "high"
	}
}

func translateContent(providerName string, content modality.MessageContent) (Content, error) {
	if content.Parts == nil {
		return Content{Text: content.Text}, nil
	}
	parts := make([]ContentPart, len(content.Parts))
	for index, part := range content.Parts {
		translated := ContentPart{Type: part.Type, ImageURL: part.ImageURL, InputAudio: part.InputAudio}
		switch part.Type {
		case "text":
			translated.Text = &part.Text
		case "file", "document":
			file, err := translateFile(providerName, part.Attachment())
			if err != nil {
				return Content{}, err
			}
			translated.Type, translated.File = "file", file
		}
		parts[index] = translated
	}
	return Content{Parts: parts}, nil
}

func translateFile(providerName string, file *modality.FilePart) (*File, error) {
	if file == nil {
		return nil, apierror.InvalidRequest("invalid_file", "messages.content.file", "File content must include file details.")
	}
	if err := chattools.RefuseCitations(providerName, file); err != nil {
		return nil, err
	}
	switch {
	case file.FileID != "":
		return &File{FileID: file.FileID}, nil
	case file.Data == "":
		return nil, apierror.InvalidRequest("unsupported_file_source", "messages.content.file", providerName+" accepts files by file_id or inline data, not by URL.")
	case file.MimeType == "":
		return nil, apierror.InvalidRequest("missing_mime_type", "messages.content.file.mime_type", "Inline files need a mime_type.")
	}
	return &File{Filename: fileName(file), FileData: "data:" + file.MimeType + ";base64," + file.Data}, nil
}

// fileName returns the name that inline data must carry.
func fileName(file *modality.FilePart) string {
	if file.Filename == "" && file.MimeType == "application/pdf" {
		return "document.pdf"
	}
	return core.FirstNonEmpty(file.Filename, "document")
}
