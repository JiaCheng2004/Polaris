package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// ResponsesRequest is a request in the format of OpenAI's Responses. A provider
// that speaks the format gets it unchanged. Other providers get a translation,
// and the gateway refuses what it cannot translate for them. Those members are
// marked as native.
type ResponsesRequest struct {
	Model   string          `json:"model"`
	Routing *RoutingOptions `json:"routing,omitempty"`
	// Input is a text or an array of input items as JSON. Polaris stores no
	// responses, so it has to be the whole conversation.
	Input           json.RawMessage     `json:"input"`
	Instructions    string              `json:"instructions,omitempty"`
	Temperature     *float64            `json:"temperature,omitempty"`
	TopP            *float64            `json:"top_p,omitempty"`
	MaxOutputTokens int                 `json:"max_output_tokens,omitempty"`
	Stream          bool                `json:"stream,omitempty"`
	Tools           []ResponsesTool     `json:"tools,omitempty"`
	ToolChoice      json.RawMessage     `json:"tool_choice,omitempty"`
	Text            *ResponsesText      `json:"text,omitempty"`
	Reasoning       *ResponsesReasoning `json:"reasoning,omitempty"`
	Metadata        map[string]string   `json:"metadata,omitempty"`
	// User is your identifier for the person behind the request. Providers use it
	// to detect abuse.
	User string `json:"user,omitempty"`

	ParallelToolCalls *bool    `json:"parallel_tool_calls,omitempty"` // false is native
	Truncation        string   `json:"truncation,omitempty"`          // disabled; auto is native
	PromptCacheKey    string   `json:"prompt_cache_key,omitempty"`    // native
	Include           []string `json:"include,omitempty"`             // reasoning.encrypted_content, which is native
}

// ResponsesTool is a function that the caller runs.
type ResponsesTool struct {
	Type        string `json:"type"` // function
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Parameters is the JSON Schema of the arguments.
	Parameters json.RawMessage `json:"parameters,omitempty"`
	// Strict asks the provider to guarantee that the arguments follow the schema.
	// If it is nil, the provider decides.
	Strict *bool `json:"strict,omitempty"`
}

// ResponsesText is the form of the text that a model writes.
type ResponsesText struct {
	Format    *ResponsesTextFormat `json:"format,omitempty"`
	Verbosity string               `json:"verbosity,omitempty"` // medium; low and high are native
}

// ResponsesTextFormat is the form of an answer. Schema belongs to json_schema.
type ResponsesTextFormat struct {
	Type        string          `json:"type"` // text, json_object, json_schema
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
}

// ResponsesReasoning says how much a model may think before it answers.
type ResponsesReasoning struct {
	Effort  string `json:"effort,omitempty"`  // none, minimal, low, medium, high, xhigh, max
	Summary string `json:"summary,omitempty"` // native
}

// ResponsesResponse is an answer in the format of OpenAI's Responses.
type ResponsesResponse struct {
	ID        string                `json:"id"`
	Object    string                `json:"object"`
	CreatedAt int64                 `json:"created_at"`
	Status    string                `json:"status"` // in_progress, completed, incomplete, failed
	Model     string                `json:"model"`  // the model that has answered
	Output    []ResponsesOutputItem `json:"output"`
	// OutputText is the text of all messages.
	OutputText string            `json:"output_text,omitempty"`
	Usage      ResponsesUsage    `json:"usage"`
	Metadata   map[string]string `json:"metadata,omitempty"`
	// Error is set if Status is "failed".
	Error *ResponsesError `json:"error,omitempty"`
	// IncompleteDetails is set if Status is "incomplete".
	IncompleteDetails *ResponsesIncompleteDetails `json:"incomplete_details,omitempty"`
	ParallelToolCalls bool                        `json:"parallel_tool_calls"`
}

// ResponsesError tells why a response failed.
type ResponsesError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ResponsesIncompleteDetails tells why a response is incomplete.
type ResponsesIncompleteDetails struct {
	Reason string `json:"reason"`
}

// ResponsesOutputItem is a message or a function call. Items of other types, such
// as "reasoning", come only from providers that speak the format themselves.
type ResponsesOutputItem struct {
	ID      string                 `json:"id,omitempty"`
	Type    string                 `json:"type"`             // message, function_call
	Status  string                 `json:"status,omitempty"` // in_progress, completed, incomplete
	Role    string                 `json:"role,omitempty"`
	Content []ResponsesContentItem `json:"content,omitempty"`

	CallID string `json:"call_id,omitempty"`
	Name   string `json:"name,omitempty"`
	// Arguments is a JSON object as text. It is not complete if Status is
	// "incomplete".
	Arguments string `json:"arguments,omitempty"`

	// These members belong to a reasoning item. EncryptedContent is there if the
	// request included it, and lets the model go on if the item is sent back.
	Summary          json.RawMessage `json:"summary,omitempty"`
	EncryptedContent string          `json:"encrypted_content,omitempty"`
}

// ResponsesContentItem is a text with its sources, or a refusal.
type ResponsesContentItem struct {
	Type        string                `json:"type"` // output_text, refusal
	Text        string                `json:"text,omitempty"`
	Annotations []ResponsesAnnotation `json:"annotations,omitempty"`
	Refusal     string                `json:"refusal,omitempty"`
}

// ResponsesAnnotation is a source of a text. Both indexes of a url_citation are
// the end of the text if the provider does not say which words it belongs to.
type ResponsesAnnotation struct {
	Type       string `json:"type"` // url_citation
	URL        string `json:"url,omitempty"`
	Title      string `json:"title,omitempty"`
	StartIndex int    `json:"start_index,omitempty"`
	EndIndex   int    `json:"end_index,omitempty"`
}

// ResponsesUsage has the token counts of a request. The details are part of the
// input and output tokens.
type ResponsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	InputTokensDetails struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens        int `json:"output_tokens"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	TotalTokens int    `json:"total_tokens"`
	Source      string `json:"source,omitempty"`
}

// ResponsesStreamEvent is one event of a streamed answer. Type says which members
// it has. Every stream ends with "response.completed", "response.incomplete", or
// "response.failed".
type ResponsesStreamEvent struct {
	Type           string `json:"type"`
	SequenceNumber int    `json:"sequence_number,omitempty"`
	// Response comes with the begin and the end of the answer.
	Response *ResponsesResponse `json:"response,omitempty"`
	// Item comes with response.output_item.added and .done.
	Item         *ResponsesOutputItem  `json:"item,omitempty"`
	ItemID       string                `json:"item_id,omitempty"`
	OutputIndex  int                   `json:"output_index,omitempty"`
	ContentIndex int                   `json:"content_index,omitempty"`
	Part         *ResponsesContentItem `json:"part,omitempty"` // of response.content_part.added and .done
	// Delta is more of a text, a refusal, or the arguments of a call.
	Delta string `json:"delta,omitempty"`
	// Text, Refusal, and Arguments are complete.
	Text      string `json:"text,omitempty"`
	Refusal   string `json:"refusal,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// CreateResponse creates a response.
func (c *Client) CreateResponse(ctx context.Context, req *ResponsesRequest) (*ResponsesResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	payload := *req
	payload.Stream = false

	var response ResponsesResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/responses", nil, payload, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// StreamResponse opens a streaming response.
func (c *Client) StreamResponse(ctx context.Context, req *ResponsesRequest) (*ResponsesStream, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	payload := *req
	payload.Stream = true

	events, err := c.openEventStream(ctx, "/v1/responses", payload)
	if err != nil {
		return nil, err
	}
	return &ResponsesStream{eventStream: events}, nil
}

// ResponsesStream is a server-sent-event iterator over responses chunks.
type ResponsesStream struct {
	eventStream
	event ResponsesStreamEvent
}

// Next advances the iterator, returning false at end of stream or on error.
func (s *ResponsesStream) Next() bool {
	var event ResponsesStreamEvent
	if !s.next(&event) {
		return false
	}
	switch event.Type {
	case "":
		return s.fail(fmt.Errorf("decode stream event: type is required"))
	case "response.completed", "response.failed", "response.incomplete":
		s.ended = true
	}
	s.event = event
	return true
}

// Event returns the most recent event yielded by the stream.
func (s *ResponsesStream) Event() ResponsesStreamEvent { return s.event }
