package conversation

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/streaming"
)

// normalizer gives the answers of all providers the same form, so that no surface
// has to deal with the habits of one. It guarantees that
//
//   - the model, the ID and the time are set, and an answer keeps its ID;
//   - the first chunk of a choice names the assistant, on which OpenAI's libraries
//     insist, and the others do not repeat it;
//   - every choice of an answer ends for a stated reason. In a stream, exactly one
//     chunk of it has a reason, and only usage comes after that;
//   - the calls of a choice are numbered without gaps. The first fragment of one has
//     its ID and name, the others do not repeat them;
//   - the arguments of a call are never empty, unless the answer was cut off;
//   - the content of a complete message is null next to a call or a refusal if there
//     is no text, and a string otherwise.
type normalizer struct {
	provider string
	model    string // canonical ID
	id       string // for a provider that gives none
	created  int64
	choices  []*choiceState
}

type choiceState struct {
	index    int
	named    bool // whether the caller knows that the assistant speaks
	finished bool
	calls    []callState
}

type callState struct {
	id, name string
	begun    bool // whether there are arguments
}

// response normalizes a complete answer.
func (n *normalizer) response(response *modality.ChatResponse) error {
	if response == nil || len(response.Choices) == 0 {
		return apierror.InvalidResponse(n.provider + " returned an answer without choices.")
	}
	response.ID = cmp.Or(response.ID, n.id)
	response.Object = "chat.completion"
	response.Created = cmp.Or(response.Created, time.Now().Unix())
	response.Model = n.model
	response.Usage = response.Usage.Normalized()
	for i := range response.Choices {
		choice := &response.Choices[i]
		message := &choice.Message
		message.Role = "assistant"
		if text := message.Content.Text; len(message.Content.Parts) == 0 && (text == nil || *text == "") {
			message.Content = modality.NewTextContent("")
			if len(message.ToolCalls) > 0 || message.Refusal != "" {
				message.Content = modality.MessageContent{}
			}
		}
		choice.FinishReason = cmp.Or(choice.FinishReason, defaultReason(len(message.ToolCalls)))
		for j := range message.ToolCalls {
			call := &message.ToolCalls[j]
			if call.ID == "" || call.Function.Name == "" {
				return apierror.InvalidResponse(n.provider + " returned a tool call without an ID or a name.")
			}
			call.Type = "function"
			if strings.TrimSpace(call.Function.Arguments) == "" && !cutOff(choice.FinishReason) {
				call.Function.Arguments = "{}"
			}
		}
	}
	return nil
}

func defaultReason(calls int) string {
	if calls > 0 {
		return "tool_calls"
	}
	return "stop"
}

// chunk normalizes one chunk of a stream.
func (n *normalizer) chunk(chunk *modality.ChatChunk) (weight, error) {
	if chunk.Err != nil {
		return weightNone, chunk.Err
	}
	if len(chunk.Choices) == 0 && chunk.Usage == nil {
		return weightNone, streaming.Malformed(n.provider, errors.New("a chunk has neither choices nor usage"))
	}
	if n.choices == nil && chunk.ID != "" {
		n.id = chunk.ID
	}
	n.created = cmp.Or(n.created, chunk.Created, time.Now().Unix())
	chunk.ID, chunk.Object, chunk.Created, chunk.Model = n.id, "chat.completion.chunk", n.created, n.model
	if chunk.Usage != nil {
		usage := chunk.Usage.Normalized()
		chunk.Usage = &usage
	}

	worth := weightNone
	if chunk.Usage != nil {
		worth = weightStartup
	}
	kept := chunk.Choices[:0]
	for _, choice := range chunk.Choices {
		choiceWorth, err := n.choice(&choice)
		if err != nil {
			return weightNone, err
		}
		if choiceWorth != weightNone {
			kept = append(kept, choice)
		}
		worth = max(worth, choiceWorth)
	}
	chunk.Choices = kept
	if chunk.Choices == nil {
		chunk.Choices = []modality.ChatChunkChoice{} // an empty list, not null
	}
	return worth, nil
}

func (n *normalizer) choice(choice *modality.ChatChunkChoice) (weight, error) {
	if choice.Index < 0 {
		return weightNone, n.broken("a choice has a negative index")
	}
	delta := &choice.Delta
	if choice.FinishReason != nil && *choice.FinishReason == "" {
		choice.FinishReason = nil
	}
	hasOutput := delta.Content != "" || delta.Refusal != "" || len(delta.ToolCalls) > 0

	state := n.state(choice.Index)
	if state.finished {
		// Some providers repeat the finished choice next to the usage.
		if hasOutput {
			return weightNone, n.broken("a choice goes on after its end")
		}
		return weightNone, nil
	}
	delta.Role = ""
	if !state.named {
		delta.Role, state.named = "assistant", true
	}
	for i := range delta.ToolCalls {
		if err := n.fragment(state, &delta.ToolCalls[i]); err != nil {
			return weightNone, err
		}
	}
	if choice.FinishReason != nil {
		state.finish(delta, *choice.FinishReason)
		return weightOutput, nil
	}
	if hasOutput {
		return weightOutput, nil
	}
	return weightStartup, nil
}

func (n *normalizer) state(index int) *choiceState {
	i := slices.IndexFunc(n.choices, func(state *choiceState) bool { return state.index == index })
	if i < 0 {
		i = len(n.choices)
		n.choices = append(n.choices, &choiceState{index: index})
	}
	return n.choices[i]
}

// fragment normalizes a fragment of a tool call.
func (n *normalizer) fragment(state *choiceState, call *modality.ToolCallDelta) error {
	switch {
	case call.Index < 0 || call.Index > len(state.calls):
		return n.broken(fmt.Sprintf("tool call %d comes before the one in front of it", call.Index))
	case call.Index == len(state.calls):
		if call.ID == "" || call.Function.Name == "" {
			return n.broken("a tool call starts without an ID or a name")
		}
		call.Type = "function"
		state.calls = append(state.calls, callState{id: call.ID, name: call.Function.Name})
	default:
		known := state.calls[call.Index]
		if call.ID != "" && call.ID != known.id || call.Function.Name != "" && call.Function.Name != known.name {
			return n.broken("a tool call changes its ID or name")
		}
		call.ID, call.Type, call.Function.Name, call.ExtraContent = "", "", "", nil
	}
	if strings.TrimSpace(call.Function.Arguments) != "" {
		state.calls[call.Index].begun = true
	}
	return nil
}

// finish completes the calls for which the provider has sent no arguments.
func (state *choiceState) finish(delta *modality.ChatDelta, reason string) {
	state.finished = true
	for i, call := range state.calls {
		if !call.begun && !cutOff(reason) {
			delta.ToolCalls = append(delta.ToolCalls, modality.ToolCallDelta{Index: i, Function: modality.ToolCallFunctionDelta{Arguments: "{}"}})
		}
	}
}

// end returns the chunk that is missing when a stream ended properly but did not
// say why its choices did.
func (n *normalizer) end() (*modality.ChatChunk, error) {
	if len(n.choices) == 0 {
		return nil, streaming.Incomplete(n.provider)
	}
	chunk := modality.ChatChunk{ID: n.id, Object: "chat.completion.chunk", Created: n.created, Model: n.model}
	for _, state := range n.choices {
		if state.finished {
			continue
		}
		reason := defaultReason(len(state.calls))
		choice := modality.ChatChunkChoice{Index: state.index, FinishReason: &reason}
		state.finish(&choice.Delta, reason)
		chunk.Choices = append(chunk.Choices, choice)
	}
	if len(chunk.Choices) == 0 {
		return nil, nil
	}
	return &chunk, nil
}

// broken reports a stream that contradicts itself.
func (n *normalizer) broken(detail string) error {
	broken := apierror.NewError(http.StatusBadGateway, "provider_error", "provider_contract_invalid", "", "The provider emitted a stream fragment that contradicts the ones before it.")
	broken.Upstream = n.provider + ": " + detail
	return broken
}
