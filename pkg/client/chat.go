package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// ChatCompletionRequest is a request in the format of OpenAI's Chat Completions.
type ChatCompletionRequest struct {
	// Model is a model as "provider/model", or a name that the operator configured.
	Model          string                `json:"model"`
	Routing        *RoutingOptions       `json:"routing,omitempty"`
	Messages       []ChatMessage         `json:"messages"`
	Temperature    *float64              `json:"temperature,omitempty"`
	TopP           *float64              `json:"top_p,omitempty"`
	MaxTokens      int                   `json:"max_tokens,omitempty"`
	Stream         bool                  `json:"stream,omitempty"`
	Tools          []ToolDefinition      `json:"tools,omitempty"`
	ToolChoice     json.RawMessage       `json:"tool_choice,omitempty"`
	ResponseFormat *ResponseFormat       `json:"response_format,omitempty"`
	Reasoning      *ChatReasoningOptions `json:"reasoning,omitempty"`
	Stop           []string              `json:"stop,omitempty"`
	Metadata       map[string]string     `json:"metadata,omitempty"`
	// User is your identifier for the person behind the request. Providers use it
	// to detect abuse.
	User string `json:"user,omitempty"`
}

// ChatReasoningOptions says how much a model may think before it answers. A
// provider that knows only one of the two gets it translated.
type ChatReasoningOptions struct {
	Effort       string `json:"effort,omitempty"` // none, minimal, low, medium, high, xhigh, max
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

// ChatMessage is one message of a conversation. The message of an answer can be
// sent back unchanged with the next request.
type ChatMessage struct {
	Role       string         `json:"role"` // system, developer, user, assistant, tool
	Content    MessageContent `json:"content"`
	Name       string         `json:"name,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"` // of the call that a tool message answers
	ToolCalls  []ToolCall     `json:"tool_calls,omitempty"`
	// Refusal is the text of a model that declined to answer.
	Refusal string `json:"refusal,omitempty"`
}

// MessageContent is a text, or parts of different kinds.
type MessageContent struct {
	Text  *string       `json:"-"`
	Parts []ContentPart `json:"-"`
}

// MarshalJSON marshals the value to its JSON wire form.
func (content MessageContent) MarshalJSON() ([]byte, error) {
	if content.Text != nil {
		return json.Marshal(*content.Text)
	}
	return json.Marshal(content.Parts)
}

// UnmarshalJSON unmarshals the value from its JSON wire form.
func (content *MessageContent) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	switch {
	case bytes.Equal(trimmed, []byte("null")):
		content.Text = nil
		content.Parts = nil
		return nil
	case len(trimmed) > 0 && trimmed[0] == '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return err
		}
		content.Text = &text
		content.Parts = nil
		return nil
	case len(trimmed) > 0 && trimmed[0] == '[':
		var parts []ContentPart
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return err
		}
		content.Text = nil
		content.Parts = parts
		return nil
	default:
		return json.Unmarshal(trimmed, &content.Parts)
	}
}

// NewTextContent returns a text as the content of a message.
func NewTextContent(text string) MessageContent {
	return MessageContent{Text: &text}
}

// NewPartContent returns the content of a message that has several parts.
func NewPartContent(parts ...ContentPart) MessageContent {
	return MessageContent{Parts: append([]ContentPart(nil), parts...)}
}

// ContentPart is a part of a message. Type names the member that it uses.
type ContentPart struct {
	Type       string          `json:"type"` // text, refusal, image_url, input_audio, file, document
	Text       string          `json:"text,omitempty"`
	Refusal    string          `json:"refusal,omitempty"`
	ImageURL   *ImageURLPart   `json:"image_url,omitempty"`
	InputAudio *InputAudioPart `json:"input_audio,omitempty"`
	File       *FilePart       `json:"file,omitempty"`
	Document   *FilePart       `json:"document,omitempty"`
}

// ImageURLPart is an image, by its address or as a data URI.
type ImageURLPart struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

// InputAudioPart is a recording. Data is encoded as Base64.
type InputAudioPart struct {
	Data   string `json:"data"`
	Format string `json:"format"` // such as wav or mp3
}

// FilePart is a file that was uploaded to Polaris, or its address, or its content
// as Base64.
type FilePart struct {
	FileID   string `json:"file_id,omitempty"`
	URL      string `json:"url,omitempty"`
	Data     string `json:"data,omitempty"`
	Filename string `json:"filename,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	// Citations asks for the passages that the answer uses.
	Citations *bool `json:"citations,omitempty"`
}

// ToolDefinition declares a tool. Function belongs to type "function", and
// Hosted to type "hosted".
type ToolDefinition struct {
	Type     string             `json:"type"`
	Function FunctionDefinition `json:"function,omitzero"`
	Hosted   *HostedToolSpec    `json:"hosted,omitempty"`
}

// FunctionDefinition describes a function that the caller runs.
type FunctionDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Parameters is the JSON Schema of the arguments.
	Parameters json.RawMessage `json:"parameters,omitempty"`
	// Strict asks the provider to guarantee that the arguments follow the schema.
	Strict bool `json:"strict,omitempty"`
}

// HostedToolSpec selects a tool that the provider runs itself.
type HostedToolSpec struct {
	Name     string         `json:"name"`
	Provider string         `json:"provider,omitempty"`
	Config   map[string]any `json:"config,omitempty"`
}

// ResponseFormat is the form of an answer.
type ResponseFormat struct {
	Type       string             `json:"type"` // text, json_object, json_schema
	JSONSchema *JSONSchemaWrapper `json:"json_schema,omitempty"`
}

// JSONSchemaWrapper is the JSON Schema that an answer has to follow.
type JSONSchemaWrapper struct {
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
	// Strict asks the provider to guarantee that the answer follows the schema.
	Strict bool `json:"strict,omitempty"`
}

// ChatCompletionResponse is a complete answer in the format of Chat Completions.
type ChatCompletionResponse struct {
	ID      string                 `json:"id"`
	Object  string                 `json:"object"`
	Created int64                  `json:"created"`
	Model   string                 `json:"model"` // the model that has answered
	Choices []ChatCompletionChoice `json:"choices"`
	Usage   Usage                  `json:"usage"`
}

// ChatCompletionChoice is the answer and why it ended.
type ChatCompletionChoice struct {
	Index   int         `json:"index"`
	Message ChatMessage `json:"message"`
	// FinishReason is stop, length, tool_calls, content_filter, or a reason that
	// only one provider knows. With any but stop and tool_calls, the answer may be
	// incomplete.
	FinishReason string         `json:"finish_reason"`
	Citations    []ChatCitation `json:"citations,omitempty"`
}

// ToolCall is a call that the model asks for. Add it unchanged to the assistant
// message of the next request, together with its result.
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
	// ExtraContent is an opaque JSON object of the provider. Some models refuse a
	// call that comes back without it.
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
}

// ToolCallFunction is the function that a model wants to have called. Arguments
// is a JSON object as text. It is not complete if the answer was cut off, which
// the finish reason says.
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ChatCitation is a source that the model used for its answer.
type ChatCitation struct {
	Kind      string               `json:"kind"`
	SourceID  string               `json:"source_id,omitempty"`
	Title     string               `json:"title,omitempty"`
	URL       string               `json:"url,omitempty"`
	Locator   *ChatCitationLocator `json:"locator,omitempty"`
	CitedText string               `json:"cited_text,omitempty"`
	Provider  string               `json:"provider,omitempty"`
	Raw       json.RawMessage      `json:"raw,omitempty"`
}

// ChatCitationLocator is the position of the cited text in its source.
type ChatCitationLocator struct {
	StartChar int `json:"start_char,omitempty"`
	EndChar   int `json:"end_char,omitempty"`
	PageStart int `json:"page_start,omitempty"`
	PageEnd   int `json:"page_end,omitempty"`
	BlockIdx  int `json:"block_idx,omitempty"`
}

// Usage has the token counts of a request. Tokens of a special kind are part of
// the prompt or the completion tokens.
type Usage struct {
	PromptTokens       int    `json:"prompt_tokens"`
	CompletionTokens   int    `json:"completion_tokens"`
	TotalTokens        int    `json:"total_tokens"`
	CachedInputTokens  int    `json:"cached_input_tokens,omitempty"`   // read from the cache of the provider
	CacheWrite5mTokens int    `json:"cache_write_5m_tokens,omitempty"` // written to that cache for five minutes
	CacheWrite1hTokens int    `json:"cache_write_1h_tokens,omitempty"` // written to that cache for one hour
	ReasoningTokens    int    `json:"reasoning_tokens,omitempty"`
	Source             string `json:"source,omitempty"` // provider_reported, estimated, unavailable
}

// ChatCompletionChunk is one event of a streamed answer. The last one has the
// Usage.
type ChatCompletionChunk struct {
	ID      string                      `json:"id"`
	Object  string                      `json:"object"`
	Created int64                       `json:"created"`
	Model   string                      `json:"model"`
	Choices []ChatCompletionChunkChoice `json:"choices"`
	Usage   *Usage                      `json:"usage,omitempty"`
}

// ChatCompletionChunkChoice is what an event adds to an answer.
type ChatCompletionChunkChoice struct {
	Index        int       `json:"index"`
	Delta        ChatDelta `json:"delta"`
	FinishReason *string   `json:"finish_reason"`
	// Citations of the whole answer come with its finish reason.
	Citations []ChatCitation `json:"citations,omitempty"`
}

// ChatDelta is the part of a message that one chunk adds.
type ChatDelta struct {
	Role      string          `json:"role,omitempty"`
	Content   string          `json:"content,omitempty"`
	Refusal   string          `json:"refusal,omitempty"`
	ToolCalls []ToolCallDelta `json:"tool_calls,omitempty"`
}

// ToolCallDelta is one fragment of a streamed tool call. Index identifies the
// call for the whole stream. Only the first fragment of a call has an ID, a
// type, a function name, and the ExtraContent of the [ToolCall].
type ToolCallDelta struct {
	Index        int                   `json:"index"`
	ID           string                `json:"id,omitempty"`
	Type         string                `json:"type,omitempty"`
	Function     ToolCallFunctionDelta `json:"function"`
	ExtraContent json.RawMessage       `json:"extra_content,omitempty"`
}

// ToolCallFunctionDelta is the function part of a [ToolCallDelta]. The arguments
// of a call are the Arguments of its fragments, joined in order.
type ToolCallFunctionDelta struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

// CreateChatCompletion creates a chat completion.
func (c *Client) CreateChatCompletion(ctx context.Context, req *ChatCompletionRequest) (*ChatCompletionResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	payload := *req
	payload.Stream = false

	var response ChatCompletionResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/chat/completions", nil, payload, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// StreamChatCompletion opens a streaming chat completion.
func (c *Client) StreamChatCompletion(ctx context.Context, req *ChatCompletionRequest) (*ChatStream, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	payload := *req
	payload.Stream = true

	events, err := c.openEventStream(ctx, "/v1/chat/completions", payload)
	if err != nil {
		return nil, err
	}
	return newChatStream(events), nil
}

// ChatStream is a server-sent-event iterator over chat chunks.
type ChatStream struct {
	eventStream
	chunk ChatCompletionChunk
	// finished tells for each choice seen so far whether it has a finish reason.
	finished map[int]bool
}

func newChatStream(events eventStream) *ChatStream {
	return &ChatStream{eventStream: events, finished: make(map[int]bool)}
}

// Next advances the iterator, returning false at end of stream or on error.
func (s *ChatStream) Next() bool {
	var chunk ChatCompletionChunk
	if !s.next(&chunk) {
		return false
	}
	for _, choice := range chunk.Choices {
		hasReason := choice.FinishReason != nil && *choice.FinishReason != ""
		s.finished[choice.Index] = s.finished[choice.Index] || hasReason
	}
	s.mayEnd = s.allFinished()
	s.chunk = chunk
	return true
}

func (s *ChatStream) allFinished() bool {
	for _, finished := range s.finished {
		if !finished {
			return false
		}
	}
	return len(s.finished) > 0
}

// Chunk returns the current stream chunk.
func (s *ChatStream) Chunk() ChatCompletionChunk { return s.chunk }
