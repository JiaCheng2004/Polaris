package conversation

import (
	"encoding/json"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// messageWriter streams an answer in the Messages format. Its blocks come strictly
// one after the other, while a model can work on several calls at the same time. The
// caller receives one block as it grows; those behind a call wait for the end.
type messageWriter struct {
	out     *sink
	message anthropicMessage
	answer  transcript
	open    *part // the block that the caller receives
}

type messageEvent struct {
	Type    string            `json:"type"`
	Message *anthropicMessage `json:"message,omitempty"`
	Index   *int              `json:"index,omitempty"`
	Block   *messageBlock     `json:"content_block,omitempty"`
	Delta   any               `json:"delta,omitempty"`
	Usage   *messageUsage     `json:"usage,omitempty"`
}

type (
	textDelta struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	inputDelta struct {
		Type        string `json:"type"`
		PartialJSON string `json:"partial_json"`
	}
	messageDelta struct {
		StopReason   *string `json:"stop_reason"`
		StopSequence *string `json:"stop_sequence"`
	}
)

func (w *messageWriter) send(event messageEvent) error { return w.out.json(event.Type, event) }

func (w *messageWriter) begin() error {
	return w.send(messageEvent{Type: "message_start", Message: &w.message})
}

func (w *messageWriter) chunk(chunk modality.ChatChunk) error { return w.answer.add(chunk) }

func (w *messageWriter) began(p *part) error {
	if w.open != nil {
		if w.open.kind == callPart {
			return nil // it can still grow
		}
		if err := w.stop(); err != nil {
			return err
		}
	}
	return w.start(p)
}

func (w *messageWriter) grew(p *part, piece string) error {
	if p != w.open {
		return nil
	}
	return w.delta(p, piece)
}

// start opens the block of a part.
func (w *messageWriter) start(p *part) error {
	w.open = p
	block := messageBlock{Type: "text", Text: new(string)}
	if p.kind == callPart {
		block = messageBlock{Type: "tool_use", ID: p.id, Name: p.name, Input: json.RawMessage("{}")}
	}
	return w.send(messageEvent{Type: "content_block_start", Index: &p.index, Block: &block})
}

func (w *messageWriter) delta(p *part, piece string) error {
	event := messageEvent{Type: "content_block_delta", Index: &p.index, Delta: textDelta{Type: "text_delta", Text: piece}}
	if p.kind == callPart {
		event.Delta = inputDelta{Type: "input_json_delta", PartialJSON: piece}
	}
	return w.send(event)
}

func (w *messageWriter) stop() error {
	return w.send(messageEvent{Type: "content_block_stop", Index: &w.open.index})
}

func (w *messageWriter) end(usage modality.Usage) error {
	if err := w.sendWaiting(); err != nil {
		return err
	}
	w.message.stopped(&w.answer)
	counts := messageUsageOf(usage)
	if err := w.send(messageEvent{Type: "message_delta", Delta: messageDelta{StopReason: w.message.StopReason}, Usage: &counts}); err != nil {
		return err
	}
	return w.send(messageEvent{Type: "message_stop"})
}

// sendWaiting closes the open block and sends those behind it.
func (w *messageWriter) sendWaiting() error {
	if w.open == nil {
		return nil
	}
	for _, p := range w.answer.parts[w.open.index+1:] {
		if err := w.stop(); err != nil {
			return err
		}
		if err := w.start(p); err != nil {
			return err
		}
		if err := w.delta(p, p.text.String()); err != nil {
			return err
		}
	}
	return w.stop()
}

func (w *messageWriter) fail(reason *apierror.APIError) error {
	return w.out.json("error", struct {
		Type string `json:"type"`
		apierror.ErrorEnvelope
	}{"error", reason.Envelope()})
}
