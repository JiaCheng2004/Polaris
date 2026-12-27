package conversation

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// transcript is an answer as the sequence of its parts: what the assistant said and
// which functions it calls, in the order in which they began.
//
// It has the first choice only. No surface that uses it lets a caller ask for more.
type transcript struct {
	listener  listener // may be nil
	parts     []*part
	calls     []*part // those of the parts that are calls
	reason    string  // the finish reason; empty while the answer goes on
	citations []modality.Citation
}

type partKind int

const (
	textPart partKind = iota
	refusalPart
	callPart
)

type part struct {
	kind     partKind
	index    int             // among the parts
	call     int             // the index of a call among the calls
	id, name string          // of a call
	state    json.RawMessage // of the provider, for a call
	text     strings.Builder // for a call, the arguments
}

// listener is told how an answer grows.
type listener interface {
	// began reports a new part, which is still empty.
	began(p *part) error
	// grew reports what was added to a part.
	grew(p *part, piece string) error
}

// transcribe returns the transcript of a complete answer. It is the one that a stream
// with the same content leads to, because it is made in the same way.
func transcribe(response *modality.ChatResponse) *transcript {
	choice := response.Choices[0]
	whole := modality.ChatChunkChoice{
		Delta:        modality.ChatDelta{Content: plainText(choice.Message.Content), Refusal: choice.Message.Refusal},
		FinishReason: &choice.FinishReason,
		Citations:    choice.Citations,
	}
	for i, call := range choice.Message.ToolCalls {
		whole.Delta.ToolCalls = append(whole.Delta.ToolCalls, modality.ToolCallDelta{
			Index:        i,
			ID:           call.ID,
			Function:     modality.ToolCallFunctionDelta{Name: call.Function.Name, Arguments: call.Function.Arguments},
			ExtraContent: call.ExtraContent,
		})
	}
	t := new(transcript)
	_ = t.add(modality.ChatChunk{Choices: []modality.ChatChunkChoice{whole}}) // only a listener can fail
	return t
}

// add extends the transcript by a chunk that a normalizer has seen.
func (t *transcript) add(chunk modality.ChatChunk) error {
	for _, choice := range chunk.Choices {
		if choice.Index != 0 {
			continue
		}
		if err := t.say(textPart, choice.Delta.Content); err != nil {
			return err
		}
		if err := t.say(refusalPart, choice.Delta.Refusal); err != nil {
			return err
		}
		for _, call := range choice.Delta.ToolCalls {
			if call.Index == len(t.calls) {
				p := &part{kind: callPart, call: call.Index, id: call.ID, name: call.Function.Name, state: call.ExtraContent}
				t.calls = append(t.calls, p)
				if err := t.begin(p); err != nil {
					return err
				}
			}
			if err := t.extend(t.calls[call.Index], call.Function.Arguments); err != nil {
				return err
			}
		}
		if choice.FinishReason != nil {
			t.reason, t.citations = *choice.FinishReason, choice.Citations
		}
	}
	return nil
}

// say adds words to the last part, or to a new one if that is something else.
func (t *transcript) say(kind partKind, piece string) error {
	if piece == "" {
		return nil
	}
	if len(t.parts) == 0 || t.parts[len(t.parts)-1].kind != kind {
		if err := t.begin(&part{kind: kind}); err != nil {
			return err
		}
	}
	return t.extend(t.parts[len(t.parts)-1], piece)
}

func (t *transcript) begin(p *part) error {
	p.index = len(t.parts)
	t.parts = append(t.parts, p)
	if t.listener == nil {
		return nil
	}
	return t.listener.began(p)
}

func (t *transcript) extend(p *part, piece string) error {
	if piece == "" {
		return nil
	}
	p.text.WriteString(piece)
	if t.listener == nil {
		return nil
	}
	return t.listener.grew(p, piece)
}

// finishReason returns why the answer ended. Some providers call it an ordinary stop
// when they were told to call a function and did.
func (t *transcript) finishReason() string {
	if t.reason == "stop" && len(t.calls) > 0 {
		return "tool_calls"
	}
	return t.reason
}

// incomplete returns why there is less than a whole answer, or "" if there is not.
func (t *transcript) incomplete() string {
	switch {
	case !cutOff(t.reason):
		return ""
	case t.reason == "length":
		return "max_output_tokens"
	default:
		return t.reason
	}
}

// cutOff reports whether a finish reason means that the model had more to say.
func cutOff(reason string) bool {
	return reason != "" && reason != "stop" && reason != "tool_calls"
}

// whole reports whether a part that has ended is complete. If the answer was cut off,
// its last text is not. A call is not without a JSON object as its arguments, which a
// model can fail to write on its own, too.
func (t *transcript) whole(p *part) bool {
	if p.kind == callPart {
		return isObject([]byte(p.text.String()))
	}
	return !cutOff(t.reason) || p.index < len(t.parts)-1
}

// refuses reports whether the model declined to answer.
func (t *transcript) refuses() bool {
	return slices.ContainsFunc(t.parts, func(p *part) bool { return p.kind == refusalPart })
}

// isLastText reports whether a part is the last text of the answer so far.
func (t *transcript) isLastText(p *part) bool {
	isText := func(p *part) bool { return p.kind == textPart }
	return isText(p) && !slices.ContainsFunc(t.parts[p.index+1:], isText)
}
