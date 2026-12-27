// Package modality describes requests and answers the way the adapters of the providers get
// and return them, with one file for each kind of model.
package modality

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
)

type ChatAdapter interface {
	Complete(ctx context.Context, req *ChatRequest) (*ChatResponse, error)
	Stream(ctx context.Context, req *ChatRequest) (<-chan ChatChunk, error)
}

type NativeJSONResponse struct {
	Payload json.RawMessage
	Model   string
	Usage   *Usage
}

type NativeJSONStreamEvent struct {
	Event   string
	Payload json.RawMessage
	Model   string
	Usage   *Usage
	Err     error
}

// FailedEvent is the last value of a native stream that ended in err.
func FailedEvent(err error) NativeJSONStreamEvent { return NativeJSONStreamEvent{Err: err} }

type NativeResponsesAdapter interface {
	CreateResponse(ctx context.Context, raw json.RawMessage, canonicalModel string) (*NativeJSONResponse, error)
	StreamResponse(ctx context.Context, raw json.RawMessage, canonicalModel string) (<-chan NativeJSONStreamEvent, error)
}

// NativeMessagesAdapter takes requests in Anthropic's format together with the beta
// features that the caller asks for in the header anthropic-beta.
type NativeMessagesAdapter interface {
	CreateMessage(ctx context.Context, raw json.RawMessage, canonicalModel string, betas []string) (*NativeJSONResponse, error)
	StreamMessage(ctx context.Context, raw json.RawMessage, canonicalModel string, betas []string) (<-chan NativeJSONStreamEvent, error)
}

type ChatRequest struct {
	Model          string            `json:"model"`
	Routing        *RoutingOptions   `json:"routing,omitempty"`
	Messages       []ChatMessage     `json:"messages"`
	Temperature    *float64          `json:"temperature,omitempty"`
	TopP           *float64          `json:"top_p,omitempty"`
	MaxTokens      int               `json:"max_tokens,omitempty"`
	Stream         bool              `json:"stream,omitempty"`
	Tools          []ToolDefinition  `json:"tools,omitempty"`
	ToolChoice     json.RawMessage   `json:"tool_choice,omitempty"`
	ResponseFormat *ResponseFormat   `json:"response_format,omitempty"`
	Reasoning      *ReasoningOptions `json:"reasoning,omitempty"`
	Stop           []string          `json:"stop,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

type ChatMessage struct {
	Role       string         `json:"role"`
	Content    MessageContent `json:"content"`
	Name       string         `json:"name,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall     `json:"tool_calls,omitempty"`
	// Refusal is set only on assistant output, when the model declined to answer.
	Refusal string `json:"refusal,omitempty"`
}

type MessageContent struct {
	Text  *string       `json:"-"`
	Parts []ContentPart `json:"-"`
}

func NewTextContent(text string) MessageContent {
	return MessageContent{Text: &text}
}

func NewPartContent(parts ...ContentPart) MessageContent {
	return MessageContent{Parts: parts}
}

func (c MessageContent) MarshalJSON() ([]byte, error) {
	if c.Text != nil {
		return json.Marshal(*c.Text)
	}
	return json.Marshal(c.Parts)
}

// UnmarshalJSONFrom reads a text or a list of parts.
func (c *MessageContent) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	*c = MessageContent{}
	if decoder.PeekKind() == '"' {
		return jsonv2.UnmarshalDecode(decoder, &c.Text)
	}
	return jsonv2.UnmarshalDecode(decoder, &c.Parts)
}

type ContentPart struct {
	Type       string          `json:"type"`
	Text       string          `json:"text,omitempty"`
	ImageURL   *ImageURLPart   `json:"image_url,omitempty"`
	InputAudio *InputAudioPart `json:"input_audio,omitempty"`
	File       *FilePart       `json:"file,omitempty"`
	Document   *FilePart       `json:"document,omitempty"`
}

// Attachment returns the file of a file or document part, and nil for any other.
func (p ContentPart) Attachment() *FilePart {
	switch p.Type {
	case "file":
		return p.File
	case "document":
		return p.Document
	default:
		return nil
	}
}

type ImageURLPart struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type InputAudioPart struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

// FilePart is a document. It has exactly one of FileID, URL, and Data, which is standard
// Base64 and needs a MimeType.
type FilePart struct {
	FileID    string `json:"file_id,omitempty"`
	URL       string `json:"url,omitempty"`
	Data      string `json:"data,omitempty"`
	Filename  string `json:"filename,omitempty"`
	MimeType  string `json:"mime_type,omitempty"`
	Citations *bool  `json:"citations,omitempty"`
}

type ToolDefinition struct {
	Type     string             `json:"type"`
	Function FunctionDefinition `json:"function"`
	Hosted   *HostedToolSpec    `json:"hosted,omitempty"`
}

type FunctionDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	// Strict asks for arguments that are guaranteed to match Parameters.
	Strict bool `json:"strict,omitempty"`
}

type HostedToolSpec struct {
	Name     string         `json:"name"`
	Provider string         `json:"provider,omitempty"`
	Config   map[string]any `json:"config,omitempty"`
}

type ResponseFormat struct {
	Type       string             `json:"type"`
	JSONSchema *JSONSchemaWrapper `json:"json_schema,omitempty"`
}

type JSONSchemaWrapper struct {
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
	Strict      bool            `json:"strict,omitempty"`
}

type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
	// ExtraContent is opaque provider state that belongs to the call, such as the
	// thought signature of a Gemini model. Clients return it with the call, and
	// only the provider that issued it reads it.
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
}

type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolCallDelta is one fragment of a streamed tool call. Index identifies the
// call within its choice for the whole stream. The first fragment of an index
// carries the call's ID, type, function name, and extra content; later fragments
// carry only more argument text, so consumers must correlate by index, never by
// ID.
type ToolCallDelta struct {
	Index        int                   `json:"index"`
	ID           string                `json:"id,omitempty"`
	Type         string                `json:"type,omitempty"`
	Function     ToolCallFunctionDelta `json:"function"`
	ExtraContent json.RawMessage       `json:"extra_content,omitempty"`
}

type ToolCallFunctionDelta struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

type ChatResponse struct {
	ID      string       `json:"id"`
	Object  string       `json:"object"`
	Created int64        `json:"created"`
	Model   string       `json:"model"`
	Choices []ChatChoice `json:"choices"`
	Usage   Usage        `json:"usage"`
}

type ChatChoice struct {
	Index        int         `json:"index"`
	Message      ChatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
	Citations    []Citation  `json:"citations,omitempty"`
}

type ChatChunk struct {
	ID      string            `json:"id"`
	Object  string            `json:"object"`
	Created int64             `json:"created"`
	Model   string            `json:"model"`
	Choices []ChatChunkChoice `json:"choices"`
	Usage   *Usage            `json:"usage,omitempty"`
	Err     error             `json:"-"`
}

// FailedChunk is the last value of a chat stream that ended in err.
func FailedChunk(err error) ChatChunk { return ChatChunk{Err: err} }

type ChatChunkChoice struct {
	Index        int       `json:"index"`
	Delta        ChatDelta `json:"delta"`
	FinishReason *string   `json:"finish_reason"`
	// Citations of the whole answer accompany its finish reason.
	Citations []Citation `json:"citations,omitempty"`
}

type ChatDelta struct {
	Role      string          `json:"role,omitempty"`
	Content   string          `json:"content,omitempty"`
	Refusal   string          `json:"refusal,omitempty"`
	ToolCalls []ToolCallDelta `json:"tool_calls,omitempty"`
}

type Usage struct {
	PromptTokens       int              `json:"prompt_tokens"`
	CompletionTokens   int              `json:"completion_tokens"`
	TotalTokens        int              `json:"total_tokens"`
	CachedInputTokens  int              `json:"cached_input_tokens,omitempty"`
	CacheWrite5mTokens int              `json:"cache_write_5m_tokens,omitempty"`
	CacheWrite1hTokens int              `json:"cache_write_1h_tokens,omitempty"`
	ReasoningTokens    int              `json:"reasoning_tokens,omitempty"`
	Source             TokenCountSource `json:"source,omitempty"`
}

// Normalized fills in what a provider left out: the total, and whether there are
// counts at all.
func (u Usage) Normalized() Usage {
	if u.TotalTokens == 0 {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}
	if u.Source == "" {
		u.Source = sourceOfCounts(u.TotalTokens)
	}
	return u
}

func sourceOfCounts(total int) TokenCountSource {
	if total > 0 {
		return TokenCountSourceProviderReported
	}
	return TokenCountSourceUnavailable
}

type Citation struct {
	Kind      string           `json:"kind"`
	SourceID  string           `json:"source_id,omitempty"`
	Title     string           `json:"title,omitempty"`
	URL       string           `json:"url,omitempty"`
	Locator   *CitationLocator `json:"locator,omitempty"`
	CitedText string           `json:"cited_text,omitempty"`
	Provider  string           `json:"provider,omitempty"`
	RawMeta   json.RawMessage  `json:"raw,omitempty"`
}

type CitationLocator struct {
	StartChar int `json:"start_char,omitempty"`
	EndChar   int `json:"end_char,omitempty"`
	PageStart int `json:"page_start,omitempty"`
	PageEnd   int `json:"page_end,omitempty"`
	BlockIdx  int `json:"block_idx,omitempty"`
}
