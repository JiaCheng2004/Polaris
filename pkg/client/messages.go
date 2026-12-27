package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// MessagesRequest is a request in the format of Anthropic's Messages. A provider
// that speaks the format gets it unchanged. Other providers get a translation,
// and the gateway refuses what it cannot translate for them. Those members are
// marked as native.
type MessagesRequest struct {
	Model         string                   `json:"model"`
	Routing       *RoutingOptions          `json:"routing,omitempty"`
	System        string                   `json:"system,omitempty"`
	Messages      []MessagesInputMessage   `json:"messages"`
	MaxTokens     int                      `json:"max_tokens"`
	Temperature   *float64                 `json:"temperature,omitempty"`
	TopP          *float64                 `json:"top_p,omitempty"`
	TopK          *int                     `json:"top_k,omitempty"` // native
	Stream        bool                     `json:"stream,omitempty"`
	StopSequences []string                 `json:"stop_sequences,omitempty"`
	Tools         []MessagesToolDefinition `json:"tools,omitempty"`
	ToolChoice    json.RawMessage          `json:"tool_choice,omitempty"`
	Thinking      *MessagesThinking        `json:"thinking,omitempty"`
	OutputConfig  *MessagesOutputConfig    `json:"output_config,omitempty"`
	CacheControl  *MessagesCacheControl    `json:"cache_control,omitempty"` // native
	ServiceTier   string                   `json:"service_tier,omitempty"`  // auto; others are native
	// ContextManagement has edits that clear old thinking or old results of tools.
	ContextManagement json.RawMessage `json:"context_management,omitempty"` // native
	// Metadata may have the entry "user_id", your identifier for the person behind
	// the request. Providers use it to detect abuse.
	Metadata map[string]string `json:"metadata,omitempty"`
}

// MessagesInputMessage is one message of a conversation. Content is a text or an
// array of [MessagesContentBlock] as JSON.
type MessagesInputMessage struct {
	Role    string          `json:"role"` // user, assistant, system
	Content json.RawMessage `json:"content"`

	// Both belong to a message of the system.
	ClearAt      string              `json:"clear_at,omitempty"`      // never; others are native
	OutputConfig *MessagesTurnConfig `json:"output_config,omitempty"` // native
}

// MessagesTurnConfig is what a message of the system changes for the answers after it.
type MessagesTurnConfig struct {
	Effort string `json:"effort,omitempty"`
}

// MessagesContentBlock is a part of a message. Those of an answer can be sent back
// unchanged as an assistant message.
type MessagesContentBlock struct {
	Type string `json:"type"` // text, image, audio, document, tool_use, tool_result, thinking, redacted_thinking
	Text string `json:"text,omitempty"`
	// Source belongs to an image, a recording, or a document.
	Source *MessagesContentSource `json:"source,omitempty"`
	Title  string                 `json:"title,omitempty"` // of a document

	// A tool_use has an ID, a Name, and an Input, which is a JSON object. Caller says
	// what used the tool, if the provider tells it.
	ID     string          `json:"id,omitempty"`
	Name   string          `json:"name,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
	Caller json.RawMessage `json:"caller,omitempty"`

	// A tool_result has the ID of the tool_use and its Content, a text or an array
	// of blocks as JSON.
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"` // native

	// These blocks come only from providers that speak the format themselves, and
	// only they accept them. An empty Thinking belongs to the block, too.
	Thinking  *string         `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Data      string          `json:"data,omitempty"`
	Citations json.RawMessage `json:"citations,omitempty"`

	CacheControl *MessagesCacheControl `json:"cache_control,omitempty"` // native
}

// MessagesContentSource is where the content of an image, a recording, or a
// document comes from.
type MessagesContentSource struct {
	Type      string `json:"type"` // base64, url, file, text
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
	FileID    string `json:"file_id,omitempty"` // of a file that was uploaded to Polaris
}

// MessagesCacheControl marks the end of what the provider should cache.
type MessagesCacheControl struct {
	Type string `json:"type"` // ephemeral
	TTL  string `json:"ttl,omitempty"`
}

// MessagesToolDefinition is a function that the caller runs.
type MessagesToolDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// InputSchema is the JSON Schema of the input.
	InputSchema json.RawMessage `json:"input_schema"`
	// Strict asks the provider to guarantee that the input follows the schema.
	Strict bool `json:"strict,omitempty"`

	// Only providers that speak the format themselves accept these. A tool whose loading
	// is deferred stays hidden until the result of another tool refers to it.
	CacheControl        *MessagesCacheControl `json:"cache_control,omitempty"`
	DeferLoading        bool                  `json:"defer_loading,omitempty"`
	EagerInputStreaming bool                  `json:"eager_input_streaming,omitempty"`
	InputExamples       []json.RawMessage     `json:"input_examples,omitempty"`
}

// MessagesThinking says whether a model thinks before it answers.
type MessagesThinking struct {
	Type         string `json:"type"`                    // enabled, adaptive, disabled
	BudgetTokens int    `json:"budget_tokens,omitempty"` // of enabled
	Display      string `json:"display,omitempty"`       // native
}

// MessagesOutputConfig says how much work an answer is worth, and its form.
type MessagesOutputConfig struct {
	Effort string                `json:"effort,omitempty"` // minimal, low, medium, high, xhigh, max
	Format *MessagesOutputFormat `json:"format,omitempty"`
}

// MessagesOutputFormat is the JSON Schema that an answer has to follow.
type MessagesOutputFormat struct {
	Type   string          `json:"type"` // json_schema
	Schema json.RawMessage `json:"schema"`
}

// MessagesResponse is an answer in the format of Anthropic's Messages.
type MessagesResponse struct {
	ID      string                 `json:"id"`
	Type    string                 `json:"type"`
	Role    string                 `json:"role"`
	Content []MessagesContentBlock `json:"content"`
	Model   string                 `json:"model"` // the model that has answered
	// StopReason is end_turn, max_tokens, tool_use, refusal, or another reason of
	// the provider.
	StopReason   string        `json:"stop_reason,omitempty"`
	StopSequence *string       `json:"stop_sequence,omitempty"`
	Usage        MessagesUsage `json:"usage"`
}

// MessagesUsage has the token counts of a request. Tokens that went through the
// cache of the provider are not part of InputTokens.
type MessagesUsage struct {
	InputTokens              int    `json:"input_tokens"`
	CacheReadInputTokens     int    `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int    `json:"cache_creation_input_tokens,omitempty"`
	OutputTokens             int    `json:"output_tokens"`
	Source                   string `json:"source,omitempty"`
}

// MessagesStreamEvent is one event of a streamed answer. Type says which members
// it has. Every stream ends with "message_stop".
type MessagesStreamEvent struct {
	Type         string                `json:"type"`
	Message      *MessagesResponse     `json:"message,omitempty"`       // of message_start
	Index        int                   `json:"index,omitempty"`         // of the content block
	ContentBlock *MessagesContentBlock `json:"content_block,omitempty"` // of content_block_start
	Delta        *MessagesDelta        `json:"delta,omitempty"`         // of content_block_delta and message_delta
	Usage        *MessagesUsage        `json:"usage,omitempty"`         // of message_delta
}

// MessagesDelta is more of a content block, or, in a message_delta, why the answer
// has ended.
type MessagesDelta struct {
	Type string `json:"type,omitempty"` // text_delta, input_json_delta, thinking_delta, signature_delta
	Text string `json:"text,omitempty"`
	// PartialJSON is a piece of the input of a tool_use. The pieces add up to a
	// JSON object.
	PartialJSON string          `json:"partial_json,omitempty"`
	Thinking    string          `json:"thinking,omitempty"`
	Signature   string          `json:"signature,omitempty"`
	Citation    json.RawMessage `json:"citation,omitempty"`

	StopReason   string  `json:"stop_reason,omitempty"`
	StopSequence *string `json:"stop_sequence,omitempty"`
}

// CreateMessage creates a message.
func (c *Client) CreateMessage(ctx context.Context, req *MessagesRequest) (*MessagesResponse, error) {
	if err := validateMessagesRequest(req); err != nil {
		return nil, err
	}
	payload := *req
	payload.Stream = false

	var response MessagesResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/messages", nil, payload, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// StreamMessage opens a streaming message.
func (c *Client) StreamMessage(ctx context.Context, req *MessagesRequest) (*MessagesStream, error) {
	if err := validateMessagesRequest(req); err != nil {
		return nil, err
	}
	payload := *req
	payload.Stream = true

	events, err := c.openEventStream(ctx, "/v1/messages", payload)
	if err != nil {
		return nil, err
	}
	return &MessagesStream{eventStream: events}, nil
}

func validateMessagesRequest(req *MessagesRequest) error {
	if req == nil {
		return fmt.Errorf("request is required")
	}
	if req.MaxTokens <= 0 {
		return fmt.Errorf("max_tokens must be greater than zero")
	}
	return nil
}

// MessagesStream is a server-sent-event iterator over messages chunks.
type MessagesStream struct {
	eventStream
	event MessagesStreamEvent
}

// Next advances the iterator, returning false at end of stream or on error.
func (s *MessagesStream) Next() bool {
	var event MessagesStreamEvent
	if !s.next(&event) {
		return false
	}
	if event.Type == "" {
		return s.fail(fmt.Errorf("decode stream event: type is required"))
	}
	s.ended = event.Type == "message_stop"
	s.event = event
	return true
}

// Event returns the most recent event yielded by the stream.
func (s *MessagesStream) Event() MessagesStreamEvent { return s.event }
