package anthropic

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/datauri"
)

const computerUseBeta = "computer-use-2025-11-24"

type messagesRequest struct {
	Model         string           `json:"model"`
	MaxTokens     int              `json:"max_tokens"`
	Messages      []message        `json:"messages"`
	System        string           `json:"system,omitempty"`
	Temperature   *float64         `json:"temperature,omitempty"`
	TopP          *float64         `json:"top_p,omitempty"`
	Stream        bool             `json:"stream,omitempty"`
	StopSequences []string         `json:"stop_sequences,omitempty"`
	Tools         []tool           `json:"tools,omitempty"`
	ToolChoice    *toolChoice      `json:"tool_choice,omitempty"`
	Thinking      *thinking        `json:"thinking,omitempty"`
	OutputConfig  *outputConfig    `json:"output_config,omitempty"`
	Metadata      *requestMetadata `json:"metadata,omitempty"`
}

type countTokensRequest struct {
	Model      string      `json:"model"`
	Messages   []message   `json:"messages"`
	System     string      `json:"system,omitempty"`
	Tools      []tool      `json:"tools,omitempty"`
	ToolChoice *toolChoice `json:"tool_choice,omitempty"`
}

type message struct {
	Role    string         `json:"role"`
	Content []contentBlock `json:"content"`
}

// contentBlock covers the block types that Polaris sends and reads.
type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Title     string          `json:"title,omitempty"`
	Source    *blockSource    `json:"source,omitempty"`
	Citations json.RawMessage `json:"citations,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	// Content is a string or a list of blocks, and is only sent.
	Content any `json:"content,omitempty"`
}

type blockSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
	FileID    string `json:"file_id,omitempty"`
}

// tool is a function definition or an Anthropic-hosted tool with its settings.
type tool map[string]any

type toolChoice struct {
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
}

type outputConfig struct {
	Effort string        `json:"effort,omitempty"`
	Format *outputFormat `json:"format,omitempty"`
}

type outputFormat struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema"`
}

type requestMetadata struct {
	UserID string `json:"user_id"`
}

func (a *ChatAdapter) translateRequest(req *modality.ChatRequest, stream bool) (*messagesRequest, error) {
	payload := &messagesRequest{
		Model:         a.wireModel(req.Model),
		MaxTokens:     req.MaxTokens,
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		Stream:        stream,
		StopSequences: req.Stop,
	}
	if payload.MaxTokens <= 0 {
		payload.MaxTokens = a.maxTokens
	}
	// The API rejects every other metadata key.
	if userID := strings.TrimSpace(req.Metadata["user_id"]); userID != "" {
		payload.Metadata = &requestMetadata{UserID: userID}
	}
	if err := payload.setMessages(req.Messages); err != nil {
		return nil, err
	}
	if err := payload.setTools(req); err != nil {
		return nil, err
	}
	if err := payload.setResponseFormat(req.ResponseFormat); err != nil {
		return nil, err
	}
	if err := payload.setReasoning(req.Reasoning); err != nil {
		return nil, err
	}
	return payload, nil
}

func (r *messagesRequest) setMessages(messages []modality.ChatMessage) error {
	var system []string
	for _, source := range messages {
		if source.Role == "system" {
			text, err := chattools.PlainText(source.Content)
			if err != nil {
				return err
			}
			if text != "" {
				system = append(system, text)
			}
			continue
		}
		translated, err := translateMessage(source)
		if err != nil {
			return err
		}
		if len(translated.Content) > 0 {
			r.Messages = append(r.Messages, translated)
		}
	}
	r.System = strings.Join(system, "\n\n")
	return nil
}

func translateMessage(source modality.ChatMessage) (message, error) {
	switch source.Role {
	case "user":
		blocks, err := contentBlocks(source.Content)
		return message{Role: "user", Content: blocks}, err
	case "assistant":
		blocks, err := contentBlocks(source.Content)
		if err != nil {
			return message{}, err
		}
		for _, call := range source.ToolCalls {
			blocks = append(blocks, contentBlock{
				Type:  "tool_use",
				ID:    chattools.PortableCallID(call.ID),
				Name:  call.Function.Name,
				Input: chattools.ArgumentsObject(call.Function.Arguments),
			})
		}
		return message{Role: "assistant", Content: blocks}, nil
	case "tool":
		// The API folds consecutive user messages into one turn, so the results of
		// parallel calls may stay separate messages.
		result := contentBlock{Type: "tool_result", ToolUseID: chattools.PortableCallID(source.ToolCallID)}
		if text, err := chattools.PlainText(source.Content); err == nil {
			result.Content = text
		} else {
			blocks, err := contentBlocks(source.Content)
			if err != nil {
				return message{}, err
			}
			result.Content = blocks
		}
		return message{Role: "user", Content: []contentBlock{result}}, nil
	default:
		return message{}, apierror.InvalidRequest("invalid_role", "messages.role", "Unsupported message role.")
	}
}

func contentBlocks(content modality.MessageContent) ([]contentBlock, error) {
	if content.Text != nil {
		if *content.Text == "" {
			return nil, nil
		}
		return []contentBlock{{Type: "text", Text: *content.Text}}, nil
	}
	blocks := make([]contentBlock, 0, len(content.Parts))
	for _, part := range content.Parts {
		switch part.Type {
		case "text":
			// The API rejects empty text blocks.
			if part.Text != "" {
				blocks = append(blocks, contentBlock{Type: "text", Text: part.Text})
			}
		case "image_url":
			if part.ImageURL == nil {
				return nil, apierror.InvalidRequest("invalid_image", "messages.content.image_url", "Image content must include image_url.")
			}
			source, err := imageSource(part.ImageURL.URL)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, contentBlock{Type: "image", Source: source})
		case "file", "document":
			block, err := fileBlock(part)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, block)
		case "input_audio":
			return nil, apierror.InvalidRequest("unsupported_audio_input", "messages.content.input_audio", "Anthropic models do not accept audio input.")
		default:
			return nil, apierror.InvalidRequest("invalid_content_part", "messages.content.type", "Unsupported content part type.")
		}
	}
	return blocks, nil
}

func imageSource(location string) (*blockSource, error) {
	if !datauri.Is(location) {
		return &blockSource{Type: "url", URL: location}, nil
	}
	mediaType, data, err := datauri.Parse(location)
	if err != nil || mediaType == "" {
		return nil, apierror.InvalidRequest("invalid_image_data_uri", "messages.content.image_url.url", "The image data URI is malformed or has no media type.")
	}
	return &blockSource{Type: "base64", MediaType: mediaType, Data: data}, nil
}

func fileBlock(part modality.ContentPart) (contentBlock, error) {
	file := part.Attachment()
	if file == nil {
		return contentBlock{}, apierror.InvalidRequest("invalid_file", "messages.content.file", "File content must include file details.")
	}
	source, err := fileSource(file)
	if err != nil {
		return contentBlock{}, err
	}
	if strings.HasPrefix(file.MimeType, "image/") {
		return contentBlock{Type: "image", Source: source}, nil
	}
	block := contentBlock{Type: "document", Title: file.Filename, Source: source}
	if file.Citations != nil && *file.Citations {
		block.Citations = json.RawMessage(`{"enabled":true}`)
	}
	return block, nil
}

func fileSource(file *modality.FilePart) (*blockSource, error) {
	switch {
	case file.FileID != "":
		return &blockSource{Type: "file", FileID: file.FileID}, nil
	case file.URL != "":
		return &blockSource{Type: "url", URL: file.URL}, nil
	case file.Data == "":
		return nil, apierror.InvalidRequest("invalid_file", "messages.content.file", "File content must include file_id, url, or data.")
	case file.MimeType == "":
		return nil, apierror.InvalidRequest("missing_mime_type", "messages.content.file.mime_type", "Inline files need a mime_type.")
	case strings.HasPrefix(file.MimeType, "text/"):
		// Text documents are sent as text; base64 is only for PDF and images.
		text, err := base64.StdEncoding.DecodeString(file.Data)
		if err != nil {
			return nil, apierror.InvalidRequest("invalid_file", "messages.content.file.data", "Inline file data must be base64.")
		}
		return &blockSource{Type: "text", MediaType: "text/plain", Data: string(text)}, nil
	default:
		return &blockSource{Type: "base64", MediaType: file.MimeType, Data: file.Data}, nil
	}
}

func (r *messagesRequest) setTools(req *modality.ChatRequest) error {
	for _, definition := range req.Tools {
		translated, err := translateTool(definition)
		if err != nil {
			return err
		}
		r.Tools = append(r.Tools, translated)
	}
	choice, err := chattools.ParseChoice(req.ToolChoice)
	if err != nil || len(r.Tools) == 0 {
		return err
	}
	switch choice.Mode {
	case chattools.ChoiceAuto:
		r.ToolChoice = &toolChoice{Type: "auto"}
	case chattools.ChoiceNone:
		r.ToolChoice = &toolChoice{Type: "none"}
	case chattools.ChoiceRequired:
		r.ToolChoice = &toolChoice{Type: "any"}
	case chattools.ChoiceNamed:
		r.ToolChoice = &toolChoice{Type: "tool", Name: choice.Name}
	}
	return nil
}

// hostedTools maps hosted tool names to Anthropic's. The versions are the ones
// that every model accepting the tool understands.
var hostedTools = map[string]struct{ kind, name string }{
	"web_search":       {"web_search_20250305", "web_search"},
	"url_context":      {"web_fetch_20250910", "web_fetch"},
	"code_interpreter": {"code_execution_20250825", "code_execution"},
	"computer_use":     {"computer_20251124", "computer"},
}

func translateTool(definition modality.ToolDefinition) (tool, error) {
	if definition.Type != "hosted" {
		translated := tool{
			"name":         definition.Function.Name,
			"input_schema": chattools.Parameters(definition.Function.Parameters),
		}
		if definition.Function.Description != "" {
			translated["description"] = definition.Function.Description
		}
		if definition.Function.Strict {
			translated["strict"] = true
		}
		return translated, nil
	}
	if definition.Hosted == nil {
		return nil, chattools.UnsupportedHostedTool("Anthropic", definition)
	}
	hosted, known := hostedTools[definition.Hosted.Name]
	if !known {
		return nil, chattools.UnsupportedHostedTool("Anthropic", definition)
	}
	translated := tool{}
	maps.Copy(translated, definition.Hosted.Config)
	translated["type"], translated["name"] = hosted.kind, hosted.name
	return translated, nil
}

func (r *messagesRequest) setResponseFormat(format *modality.ResponseFormat) error {
	if format == nil || format.Type == "" || format.Type == "text" {
		return nil
	}
	if format.Type != "json_schema" || format.JSONSchema == nil || len(format.JSONSchema.Schema) == 0 {
		return apierror.InvalidRequest("response_format_not_supported", "response_format", "Anthropic models produce JSON only against a schema; use response_format json_schema.")
	}
	r.outputConfig().Format = &outputFormat{Type: "json_schema", Schema: format.JSONSchema.Schema}
	return nil
}

func (r *messagesRequest) outputConfig() *outputConfig {
	if r.OutputConfig == nil {
		r.OutputConfig = &outputConfig{}
	}
	return r.OutputConfig
}

// requestBetas lists the beta features that a request's content depends on.
func requestBetas(req *modality.ChatRequest) []string {
	var betas []string
	usesFileID := func(part modality.ContentPart) bool {
		return part.Type == "file" && part.File != nil && part.File.FileID != "" ||
			part.Type == "document" && part.Document != nil && part.Document.FileID != ""
	}
	if slices.ContainsFunc(req.Messages, func(message modality.ChatMessage) bool {
		return slices.ContainsFunc(message.Content.Parts, usesFileID)
	}) {
		betas = append(betas, filesBeta)
	}
	if slices.ContainsFunc(req.Tools, func(definition modality.ToolDefinition) bool {
		return definition.Hosted != nil && definition.Hosted.Name == "computer_use"
	}) {
		betas = append(betas, computerUseBeta)
	}
	return betas
}
