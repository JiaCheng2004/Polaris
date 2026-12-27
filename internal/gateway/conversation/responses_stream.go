package conversation

import (
	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// responseWriter streams an answer in the Responses format, in which several items
// can grow at the same time.
type responseWriter struct {
	out      *sink
	response openAIResponse
	answer   transcript
}

type responseEvent struct {
	Type           string          `json:"type"`
	SequenceNumber uint64          `json:"sequence_number"`
	Response       *openAIResponse `json:"response,omitempty"`
	OutputIndex    *int            `json:"output_index,omitempty"`
	Item           any             `json:"item,omitempty"`
	ItemID         string          `json:"item_id,omitempty"`
	ContentIndex   *int            `json:"content_index,omitempty"`
	Part           *outputContent  `json:"part,omitempty"`
	Delta          string          `json:"delta,omitempty"`
	Logprobs       *[]struct{}     `json:"logprobs,omitempty"`
	Text           *string         `json:"text,omitempty"`
	Refusal        *string         `json:"refusal,omitempty"`
	Name           string          `json:"name,omitempty"`
	Arguments      *string         `json:"arguments,omitempty"`
}

func (w *responseWriter) send(event responseEvent) error {
	event.SequenceNumber = w.out.sent
	return w.out.json(event.Type, event)
}

func (w *responseWriter) begin() error {
	if err := w.send(responseEvent{Type: "response.created", Response: &w.response}); err != nil {
		return err
	}
	return w.send(responseEvent{Type: "response.in_progress", Response: &w.response})
}

func (w *responseWriter) chunk(chunk modality.ChatChunk) error { return w.answer.add(chunk) }

// began announces a new item. The one in front of it is complete, unless it is a
// call, which can still grow.
func (w *responseWriter) began(p *part) error {
	if p.index > 0 {
		if previous := w.answer.parts[p.index-1]; previous.kind != callPart {
			if err := w.complete(previous); err != nil {
				return err
			}
		}
	}
	added := responseEvent{Type: "response.output_item.added", OutputIndex: &p.index}
	if p.kind == callPart {
		added.Item = outputCall{ID: w.response.itemID(p), Type: "function_call", Status: "in_progress", CallID: p.id, Name: p.name}
		return w.send(added)
	}
	added.Item = outputMessage{ID: w.response.itemID(p), Type: "message", Status: "in_progress", Role: "assistant", Content: []outputContent{}}
	if err := w.send(added); err != nil {
		return err
	}
	content := w.answer.content(p)
	return w.send(responseEvent{Type: "response.content_part.added", ItemID: w.response.itemID(p), OutputIndex: &p.index, ContentIndex: new(int), Part: &content})
}

func (w *responseWriter) grew(p *part, piece string) error {
	event := responseEvent{ItemID: w.response.itemID(p), OutputIndex: &p.index, Delta: piece}
	switch p.kind {
	case callPart:
		event.Type = "response.function_call_arguments.delta"
	case refusalPart:
		event.Type, event.ContentIndex = "response.refusal.delta", new(int)
	default:
		event.Type, event.ContentIndex, event.Logprobs = "response.output_text.delta", new(int), &[]struct{}{}
	}
	return w.send(event)
}

// complete ends the item of a part.
func (w *responseWriter) complete(p *part) error {
	done := responseEvent{ItemID: w.response.itemID(p), OutputIndex: &p.index}
	if p.kind == callPart {
		arguments := p.text.String()
		done.Type, done.Name, done.Arguments = "response.function_call_arguments.done", p.name, &arguments
		if err := w.send(done); err != nil {
			return err
		}
	} else {
		content := w.answer.content(p)
		done.ContentIndex = new(int)
		ended := done
		ended.Type, ended.Part = "response.content_part.done", &content
		if p.kind == refusalPart {
			done.Type, done.Refusal = "response.refusal.done", content.Refusal
		} else {
			done.Type, done.Text, done.Logprobs = "response.output_text.done", content.Text, content.Logprobs
		}
		if err := w.send(done); err != nil {
			return err
		}
		if err := w.send(ended); err != nil {
			return err
		}
	}
	return w.send(responseEvent{Type: "response.output_item.done", OutputIndex: &p.index, Item: w.response.item(&w.answer, p)})
}

func (w *responseWriter) end(usage modality.Usage) error {
	parts := w.answer.parts
	for _, p := range parts {
		if p.kind == callPart || p.index == len(parts)-1 {
			if err := w.complete(p); err != nil {
				return err
			}
		}
	}
	w.response.finish(&w.answer, usage)
	return w.send(responseEvent{Type: "response." + w.response.Status, Response: &w.response})
}

func (w *responseWriter) fail(reason *apierror.APIError) error {
	return w.out.json("error", struct {
		Type           string `json:"type"`
		SequenceNumber uint64 `json:"sequence_number"`
		Code           string `json:"code"`
		Message        string `json:"message"`
		Param          string `json:"param,omitempty"`
		apierror.ErrorEnvelope
	}{"error", w.out.sent, reason.Code, reason.Message, reason.Param, reason.Envelope()})
}
