package openaicompat

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/chattools"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
)

// streamChunk is the upstream chunk as sent. It differs from modality.ChatChunk
// only where a provider may omit a member whose absence is meaningful.
type streamChunk struct {
	ID      string          `json:"id"`
	Created int64           `json:"created"`
	Choices []streamChoice  `json:"choices"`
	Usage   *modality.Usage `json:"usage"`
	Error   *WireError      `json:"error"`
	// Some servers report an error without the enclosing object.
	Message scalar `json:"message"`
	Type    scalar `json:"type"`
	Code    scalar `json:"code"`
}

type streamChoice struct {
	Index        int         `json:"index"`
	Delta        streamDelta `json:"delta"`
	FinishReason *string     `json:"finish_reason"`
	Error        *WireError  `json:"error"`
}

type streamDelta struct {
	Role      string           `json:"role"`
	Content   plainText        `json:"content"`
	Refusal   string           `json:"refusal"`
	ToolCalls []streamToolCall `json:"tool_calls"`
}

type streamToolCall struct {
	// Index is a pointer because an omitted index is not index zero.
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// failure returns the error a chunk carries, wherever the provider put it.
func (c *streamChunk) failure() *WireError {
	if c.Error != nil {
		return c.Error
	}
	if c.Message != "" {
		return &WireError{Message: c.Message, Type: c.Type, Code: c.Code}
	}
	for _, choice := range c.Choices {
		if choice.Error != nil {
			return choice.Error
		}
		if choice.reason() == "error" {
			return &WireError{}
		}
	}
	return nil
}

// reason returns why the choice has ended, or "" if it goes on. xAI documents
// end_turn for chunks that are not the last one.
func (c *streamChoice) reason() string {
	if c.FinishReason == nil || *c.FinishReason == "end_turn" {
		return ""
	}
	return finishReason(*c.FinishReason)
}

// DecodeStream reads an OpenAI-compatible SSE body and delivers canonical chunks
// to dst, under the model ID that clients use. The stream is complete at the
// [DONE] marker or, for servers that omit it, once every choice has reported its
// finish reason.
func DecodeStream(ctx context.Context, providerName string, r io.Reader, model string, dst chan<- modality.ChatChunk) error {
	decoder := streamDecoder{provider: providerName, model: model, choices: map[int]*choiceState{}}
	complete, err := streaming.ReadEvents(providerName, r, func(_ string, data []byte) (bool, error) {
		if string(data) == "[DONE]" {
			return true, nil
		}
		var wire streamChunk
		if err := json.Unmarshal(data, &wire); err != nil {
			return false, streaming.Malformed(providerName, err)
		}
		if failure := wire.failure(); failure != nil {
			return false, failure.Reported(providerName)
		}
		if len(wire.Choices) == 0 && wire.Usage == nil {
			return false, nil // Azure reports what its filter found in the prompt this way.
		}
		chunk, err := decoder.canonical(wire)
		if err != nil {
			return false, err
		}
		return false, streaming.Send(ctx, dst, chunk)
	})
	if err != nil || complete {
		return err
	}
	if len(decoder.choices) == 0 {
		return streaming.Incomplete(providerName)
	}
	for _, choice := range decoder.choices {
		if !choice.finished {
			return streaming.Incomplete(providerName)
		}
	}
	return nil
}

type streamDecoder struct {
	provider string
	model    string
	choices  map[int]*choiceState
}

// choiceState is what the decoder remembers about one choice between chunks.
type choiceState struct {
	finished bool
	calls    toolCallCorrelator
}

func (d *streamDecoder) canonical(wire streamChunk) (modality.ChatChunk, error) {
	chunk := modality.ChatChunk{
		ID:      wire.ID,
		Object:  "chat.completion.chunk",
		Created: wire.Created,
		Model:   d.model,
		Choices: make([]modality.ChatChunkChoice, 0, len(wire.Choices)),
	}
	if chunk.Created == 0 {
		chunk.Created = time.Now().Unix()
	}
	if wire.Usage != nil {
		usage := completeUsage(*wire.Usage)
		chunk.Usage = &usage
	}
	for _, choice := range wire.Choices {
		state := d.choices[choice.Index]
		if state == nil {
			state = &choiceState{}
			d.choices[choice.Index] = state
		}
		canonical := modality.ChatChunkChoice{
			Index: choice.Index,
			Delta: modality.ChatDelta{Role: choice.Delta.Role, Content: string(choice.Delta.Content), Refusal: choice.Delta.Refusal},
		}
		if reason := choice.reason(); reason != "" {
			canonical.FinishReason = &reason
			state.finished = true
		}
		for _, call := range choice.Delta.ToolCalls {
			if fragment, named := state.calls.fragment(call); named {
				canonical.Delta.ToolCalls = append(canonical.Delta.ToolCalls, fragment)
			}
		}
		if state.finished && state.calls.unnamed() {
			return modality.ChatChunk{}, invalidResponse(d.provider, "returned a tool call without a function name.")
		}
		chunk.Choices = append(chunk.Choices, canonical)
	}
	return chunk, nil
}

// toolCallCorrelator assigns every fragment of one choice to a stable call
// index. OpenAI correlates by index alone, but compatible servers deviate: some
// omit the index, some send index zero for every parallel call, some repeat or
// regenerate the ID on each fragment, and some send the function name only after
// the ID.
type toolCallCorrelator struct {
	calls []correlatedCall
	last  int // position in calls of the most recent fragment
	named int // number of calls whose function is known
}

type correlatedCall struct {
	upstream  int // index sent by the provider, or -1
	id        string
	canonical int    // index in the canonical stream, or -1 while the name is unknown
	pending   string // arguments received before the name
}

// fragment returns the canonical form of call. It holds a call back, and returns
// false, until the provider has named the function, because the first canonical
// fragment of a call carries its name.
func (c *toolCallCorrelator) fragment(call streamToolCall) (modality.ToolCallDelta, bool) {
	position := c.locate(call)
	if position == len(c.calls) {
		opened := correlatedCall{upstream: -1, id: core.FirstNonEmpty(call.ID, chattools.NewCallID()), canonical: -1}
		if call.Index != nil {
			opened.upstream = *call.Index
		}
		c.calls = append(c.calls, opened)
	}
	c.last = position
	known := &c.calls[position]
	if known.canonical >= 0 {
		return modality.ToolCallDelta{
			Index:    known.canonical,
			Function: modality.ToolCallFunctionDelta{Arguments: call.Function.Arguments},
		}, true
	}
	known.pending += call.Function.Arguments
	if strings.TrimSpace(call.Function.Name) == "" {
		return modality.ToolCallDelta{}, false
	}
	known.canonical = c.named
	c.named++
	return modality.ToolCallDelta{
		Index:    known.canonical,
		ID:       known.id,
		Type:     "function",
		Function: modality.ToolCallFunctionDelta{Name: call.Function.Name, Arguments: known.pending},
	}, true
}

// locate returns the position of the call that a fragment continues, or
// len(c.calls) when it opens a new one.
func (c *toolCallCorrelator) locate(call streamToolCall) int {
	names := strings.TrimSpace(call.Function.Name) != ""
	// Search newest first: when a server reuses index zero, unnamed fragments
	// belong to the most recent call that index opened.
	for position, candidate := range slices.Backward(c.calls) {
		if call.ID != "" && call.ID == candidate.id {
			return position
		}
		// A named fragment with another ID is a new call, unless the call it could
		// continue is still waiting for its name.
		continues := !names || call.ID == "" || candidate.canonical < 0
		if call.Index != nil && *call.Index == candidate.upstream && continues {
			return position
		}
	}
	if call.Index == nil && !names && len(c.calls) > 0 {
		return c.last
	}
	return len(c.calls)
}

func (c *toolCallCorrelator) unnamed() bool { return c.named < len(c.calls) }
