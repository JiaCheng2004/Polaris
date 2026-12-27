package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	// What an assistant message is: a remark before function calls, or the answer.
	phaseCommentary  = "commentary"
	phaseFinalAnswer = "final_answer"

	// paragraph separates the messages of one answer.
	paragraph = "\n\n"
)

// Complete answers through Chat Completions, or through the Responses API if only
// that can serve req.
func (a *ChatAdapter) Complete(ctx context.Context, req *modality.ChatRequest) (*modality.ChatResponse, error) {
	providerModel := core.ProviderModelName(req.Model, a.model)
	if !needsResponses(req, providerModel) {
		return a.ChatAdapter.Complete(ctx, req)
	}
	payload, err := newResponsesRequest(req, providerModel, false)
	if err != nil {
		return nil, err
	}
	var wire chatResult
	var response *modality.ChatResponse
	if err := a.client.JSONValidate(ctx, http.MethodPost, "/responses", payload, &wire, func() (err error) {
		response, err = wire.canonical(a.client.ProviderName(), core.FirstNonEmpty(req.Model, a.model), wantsDocument(req))
		return err
	}, transport.WithRetryable()); err != nil {
		return nil, err
	}
	return response, nil
}

// Stream does the same as Complete, piece by piece.
func (a *ChatAdapter) Stream(ctx context.Context, req *modality.ChatRequest) (<-chan modality.ChatChunk, error) {
	providerModel := core.ProviderModelName(req.Model, a.model)
	if !needsResponses(req, providerModel) {
		return a.ChatAdapter.Stream(ctx, req)
	}
	payload, err := newResponsesRequest(req, providerModel, true)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Stream(ctx, http.MethodPost, "/responses", payload, transport.WithRetryable())
	if err != nil {
		return nil, err
	}
	provider := a.client.ProviderName()
	decoder := newChatDecoder(provider, core.FirstNonEmpty(req.Model, a.model), wantsDocument(req))
	return streaming.Decode(ctx, provider, resp.Body, modality.FailedChunk, func(dst chan<- modality.ChatChunk) error {
		return decoder.decode(ctx, resp.Body, dst)
	}), nil
}

// wantsDocument reports whether the answer has to be a JSON document, which a
// remark in front of it would break.
func wantsDocument(req *modality.ChatRequest) bool {
	return req.ResponseFormat != nil && strings.HasPrefix(req.ResponseFormat.Type, "json")
}

// chatResult is a response, or what an event of a stream tells about it.
type chatResult struct {
	ID         string       `json:"id"`
	CreatedAt  float64      `json:"created_at"`
	Status     string       `json:"status"`
	Output     []outputItem `json:"output"`
	Incomplete struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Usage *responsesUsage         `json:"usage"`
	Error *openaicompat.WireError `json:"error"`
}

// outputItem is a message, a function call, or a thought.
type outputItem struct {
	Type    string `json:"type"`
	Phase   string `json:"phase"`
	Content []struct {
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"content"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	thought
}

func (r *chatResult) canonical(provider, model string, document bool) (*modality.ChatResponse, error) {
	if r.Error != nil || r.Status == "failed" {
		return nil, failure(provider, r.Error)
	}
	message := modality.ChatMessage{Role: "assistant"}
	var texts []string
	var thoughts []thought
	for _, item := range r.Output {
		switch item.Type {
		case "reasoning":
			thoughts = append(thoughts, item.thought)
		case "message":
			var text string
			for _, part := range item.Content {
				text += part.Text
				message.Refusal += part.Refusal
			}
			if text != "" && !item.breaks(document) {
				texts = append(texts, text)
			}
		case "function_call":
			call, err := item.call(thoughts)
			if err != nil {
				return nil, err
			}
			message.ToolCalls, thoughts = append(message.ToolCalls, call), nil
		}
	}
	if texts != nil {
		message.Content = modality.NewTextContent(strings.Join(texts, paragraph))
	}
	reason, err := r.finishReason(message.ToolCalls != nil)
	if err != nil {
		return nil, err
	}
	usage, err := r.Usage.reported()
	if err != nil {
		return nil, err
	}
	response := &modality.ChatResponse{
		ID:      r.ID,
		Object:  "chat.completion",
		Created: r.created(),
		Model:   model,
		Choices: []modality.ChatChoice{{Message: message, FinishReason: reason}},
	}
	if usage != nil {
		response.Usage = *usage
	}
	return response, nil
}

func (r *chatResult) created() int64 {
	if r.CreatedAt <= 0 {
		return time.Now().Unix()
	}
	return int64(r.CreatedAt)
}

func (r *chatResult) finishReason(calls bool) (string, error) {
	switch {
	case r.Status == "incomplete" && r.Incomplete.Reason == "content_filter":
		return "content_filter", nil
	case r.Status == "incomplete":
		return "length", nil
	case r.Status != "completed":
		return "", invalidResponse("returned an unfinished response.")
	case calls:
		return "tool_calls", nil
	}
	return "stop", nil
}

func (i *outputItem) breaks(document bool) bool {
	return document && i.Phase == phaseCommentary
}

func (i *outputItem) call(thoughts []thought) (modality.ToolCall, error) {
	if strings.TrimSpace(i.CallID) == "" || strings.TrimSpace(i.Name) == "" {
		return modality.ToolCall{}, invalidResponse("returned a function call without an ID or a name.")
	}
	return modality.ToolCall{
		ID:           i.CallID,
		Type:         "function",
		Function:     modality.ToolCallFunction{Name: i.Name, Arguments: i.Arguments},
		ExtraContent: extraContent(thoughts),
	}, nil
}

// thought is a piece of reasoning, which only OpenAI can read. Because responses
// are not stored, a model forgets it unless it comes back with the function call
// that it led to.
type thought struct {
	ID               string `json:"id"`
	EncryptedContent string `json:"encrypted_content"`
}

// callState is the extra content of a tool call.
type callState struct {
	OpenAI struct {
		Reasoning []thought `json:"reasoning"`
	} `json:"openai"`
}

func thoughtsOf(call modality.ToolCall) []thought {
	var state callState
	_ = json.Unmarshal(call.ExtraContent, &state)
	return state.OpenAI.Reasoning
}

func extraContent(thoughts []thought) json.RawMessage {
	var state callState
	for _, thought := range thoughts {
		if thought.EncryptedContent != "" {
			state.OpenAI.Reasoning = append(state.OpenAI.Reasoning, thought)
		}
	}
	if state.OpenAI.Reasoning == nil {
		return nil
	}
	encoded, _ := json.Marshal(state)
	return encoded
}

// chatDecoder turns the events of a Responses stream into chat chunks.
type chatDecoder struct {
	provider, model string
	document        bool

	id       string
	created  int64
	started  bool
	thoughts []thought    // that have led to no call yet
	calls    map[int]int  // the index of a call by its position in the output
	remarks  map[int]bool // the positions of messages that are left out
	speaker  int          // the position of the last message with text, or -1
}

func newChatDecoder(provider, model string, document bool) *chatDecoder {
	return &chatDecoder{
		provider: provider, model: model, document: document,
		created: time.Now().Unix(), calls: map[int]int{}, remarks: map[int]bool{}, speaker: -1,
	}
}

type chatEvent struct {
	Type     string          `json:"type"`
	Position int             `json:"output_index"`
	Delta    json.RawMessage `json:"delta"` // no string in every event
	Item     outputItem      `json:"item"`
	Response chatResult      `json:"response"`
}

func (d *chatDecoder) decode(ctx context.Context, body io.Reader, dst chan<- modality.ChatChunk) error {
	complete, err := streaming.ReadEvents(d.provider, body, func(_ string, data []byte) (bool, error) {
		known, err := readEvent(d.provider, data)
		if err != nil {
			return false, err
		}
		var event chatEvent
		if err := json.Unmarshal(data, &event); err != nil {
			return false, streaming.Malformed(d.provider, err)
		}
		choice, err := d.choice(&event)
		if err != nil || choice == nil {
			return false, err
		}
		return choice.FinishReason != nil, streaming.Send(ctx, dst, d.chunk(*choice, known.Usage))
	})
	if err != nil || complete {
		return err
	}
	return streaming.Incomplete(d.provider)
}

// choice returns what an event adds to the answer, or nil if it adds nothing.
func (d *chatDecoder) choice(event *chatEvent) (*modality.ChatChunkChoice, error) {
	switch event.Type {
	case "response.created":
		d.id, d.created = event.Response.ID, event.Response.created()
	case "response.output_item.added":
		return d.open(event)
	case "response.output_item.done":
		if event.Item.Type == "reasoning" {
			d.thoughts = append(d.thoughts, event.Item.thought)
		}
	case "response.output_text.delta", "response.refusal.delta", "response.function_call_arguments.delta":
		return d.extend(event)
	case "response.completed", "response.incomplete":
		event.Response.Status = strings.TrimPrefix(event.Type, "response.")
		reason, err := event.Response.finishReason(len(d.calls) > 0)
		return &modality.ChatChunkChoice{FinishReason: &reason}, err
	}
	return nil, nil
}

// open begins a message or a call.
func (d *chatDecoder) open(event *chatEvent) (*modality.ChatChunkChoice, error) {
	d.remarks[event.Position] = event.Item.breaks(d.document)
	if event.Item.Type != "function_call" {
		return nil, nil
	}
	call, err := event.Item.call(d.thoughts)
	if err != nil {
		return nil, err
	}
	index := len(d.calls)
	d.calls[event.Position], d.thoughts = index, nil
	return callChoice(modality.ToolCallDelta{
		Index:        index,
		ID:           call.ID,
		Type:         call.Type,
		Function:     modality.ToolCallFunctionDelta(call.Function),
		ExtraContent: call.ExtraContent,
	}), nil
}

// extend continues a message or the arguments of a call.
func (d *chatDecoder) extend(event *chatEvent) (*modality.ChatChunkChoice, error) {
	var text string
	if err := json.Unmarshal(event.Delta, &text); err != nil {
		return nil, streaming.Malformed(d.provider, err)
	}
	switch event.Type {
	case "response.output_text.delta":
		return d.say(event.Position, text), nil
	case "response.refusal.delta":
		return &modality.ChatChunkChoice{Delta: modality.ChatDelta{Refusal: text}}, nil
	}
	index, known := d.calls[event.Position]
	if !known {
		return nil, invalidResponse("returned arguments without a function call.")
	}
	return callChoice(modality.ToolCallDelta{Index: index, Function: modality.ToolCallFunctionDelta{Arguments: text}}), nil
}

func (d *chatDecoder) say(position int, text string) *modality.ChatChunkChoice {
	if text == "" || d.remarks[position] {
		return nil
	}
	if d.speaker >= 0 && d.speaker != position {
		text = paragraph + text
	}
	d.speaker = position
	return &modality.ChatChunkChoice{Delta: modality.ChatDelta{Content: text}}
}

func callChoice(call modality.ToolCallDelta) *modality.ChatChunkChoice {
	return &modality.ChatChunkChoice{Delta: modality.ChatDelta{ToolCalls: []modality.ToolCallDelta{call}}}
}

func (d *chatDecoder) chunk(choice modality.ChatChunkChoice, usage *modality.Usage) modality.ChatChunk {
	if !d.started {
		d.started = true
		choice.Delta.Role = "assistant"
	}
	return modality.ChatChunk{
		ID:      d.id,
		Object:  "chat.completion.chunk",
		Created: d.created,
		Model:   d.model,
		Choices: []modality.ChatChunkChoice{choice},
		Usage:   usage,
	}
}
