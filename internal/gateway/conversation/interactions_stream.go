package conversation

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

// interactionWriter streams an answer as canonical events. Items begin when the model
// begins them and are completed together at the end, because only then it is known
// which sources the text has.
type interactionWriter struct {
	*interaction
	out   *sink
	usage modality.Usage // the last that has arrived
	final bool           // the provider has finished
}

func (w *interactionWriter) send(event protocolv1.Event) error {
	event.ProtocolVersion = protocolv1.Version
	event.ID = fmt.Sprintf("evt_%012d", w.out.sent)
	event.Sequence = w.out.sent
	event.Timestamp = time.Now().UTC()
	event.InteractionID = w.id()
	event.Provider, event.Model = w.model.Provider, w.model.ID
	if err := event.Validate(); err != nil {
		return unrepresentable("The provider emitted a stream fragment that cannot be represented by the canonical interaction protocol.", err)
	}
	return w.out.json(string(event.Type), event)
}

// sendAll sends events up to the first failure.
func (w *interactionWriter) sendAll(events ...protocolv1.Event) error {
	for _, event := range events {
		if err := w.send(event); err != nil {
			return err
		}
	}
	return nil
}

func (w *interactionWriter) begin() error {
	created := &protocolv1.InteractionState{
		Status:           protocolv1.InteractionStatusCreated,
		RequestedModel:   w.surface.model,
		ResolvedProvider: w.model.Provider,
		ResolvedModel:    w.model.ID,
		CreatedAt:        time.Now().UTC(),
	}
	err := w.sendAll(
		protocolv1.Event{Type: protocolv1.EventInteractionCreated, State: created},
		protocolv1.Event{Type: protocolv1.EventInteractionInProgress, State: &protocolv1.InteractionState{Status: protocolv1.InteractionStatusInProgress}},
	)
	if err != nil {
		return err
	}
	return w.warn(w.accepted())
}

func (w *interactionWriter) warn(warnings []protocolv1.Warning) error {
	for _, warning := range warnings {
		if err := w.send(protocolv1.Event{Type: protocolv1.EventWarning, Warning: &warning}); err != nil {
			return err
		}
	}
	return nil
}

func (w *interactionWriter) chunk(chunk modality.ChatChunk) error {
	if chunk.Usage != nil {
		w.usage = *chunk.Usage
	}
	return w.answer.add(chunk)
}

func (w *interactionWriter) began(p *part) error {
	item := &protocolv1.Item{ID: w.itemID(p), Status: protocolv1.ItemStatusInProgress}
	added := protocolv1.Event{Type: protocolv1.EventOutputItemAdded, ItemID: item.ID, OutputIndex: p.index, Item: item}
	if p.kind == callPart {
		item.Type, item.FunctionCall = protocolv1.ItemTypeFunctionCall, w.call(p)
		return w.send(added)
	}
	item.Type, item.Message = protocolv1.ItemTypeMessage, &protocolv1.Message{Role: protocolv1.RoleAssistant, Content: []protocolv1.ContentPart{}}
	return w.sendAll(added, protocolv1.Event{
		Type: protocolv1.EventContentPartAdded, ItemID: item.ID, OutputIndex: p.index,
		Part: &protocolv1.ContentPart{Type: contentType(p), Text: new(string)},
	})
}

func (w *interactionWriter) grew(p *part, piece string) error {
	event := protocolv1.Event{ItemID: w.itemID(p), OutputIndex: p.index, Delta: &piece}
	switch p.kind {
	case callPart:
		event.Type, event.ToolCallIndex = protocolv1.EventFunctionArgumentsDelta, p.call
	case refusalPart:
		event.Type = protocolv1.EventRefusalDelta
	default:
		event.Type = protocolv1.EventTextDelta
	}
	return w.send(event)
}

func (w *interactionWriter) end(usage modality.Usage) error {
	w.usage, w.final = usage, true
	if len(w.answer.parts) == 0 {
		if err := w.answer.begin(new(part)); err != nil {
			return err
		}
	}
	for _, p := range w.answer.parts {
		if err := w.complete(p); err != nil {
			return err
		}
	}
	if err := w.warn(w.omitted()); err != nil {
		return err
	}
	report := usageReport(w.usage, w.model, true)
	state := new(protocolv1.InteractionState)
	state.Status, state.Incomplete = w.status()
	return w.sendAll(
		protocolv1.Event{Type: protocolv1.EventUsageFinal, Usage: &report},
		protocolv1.Event{Type: protocolv1.EventType("interaction." + string(state.Status)), State: state},
	)
}

// complete ends the item of a part.
func (w *interactionWriter) complete(p *part) error {
	item := w.item(p)
	done := protocolv1.Event{Type: protocolv1.EventOutputItemCompleted, ItemID: item.ID, OutputIndex: p.index, Item: &item}
	if p.kind == callPart {
		return w.send(done)
	}
	for i, content := range item.Message.Content {
		event := protocolv1.Event{Type: protocolv1.EventContentPartAdded, ItemID: item.ID, OutputIndex: p.index, ContentIndex: i, Part: &content}
		if i > 0 { // the text itself has been added before
			if err := w.send(event); err != nil {
				return err
			}
		}
		event.Type = protocolv1.EventContentPartCompleted
		if err := w.send(event); err != nil {
			return err
		}
	}
	return w.send(done)
}

func (w *interactionWriter) fail(reason *apierror.APIError) error {
	failure := &protocolv1.ProtocolError{Code: reason.Code, Message: reason.Message, Path: reason.Param}
	if class := reason.Class(); class != apierror.ClassFinal {
		failure.Provider = w.model.Provider
		failure.Retryable = class == apierror.ClassTransient || class == apierror.ClassRefused
	}
	if reason.Details != nil {
		failure.Details, _ = json.Marshal(reason.Details)
	}
	report := usageReport(w.usage, w.model, w.final)
	return w.sendAll(
		protocolv1.Event{Type: protocolv1.EventError, Error: failure},
		protocolv1.Event{Type: protocolv1.EventUsageFinal, Usage: &report},
		protocolv1.Event{Type: protocolv1.EventInteractionFailed, State: &protocolv1.InteractionState{Status: protocolv1.InteractionStatusFailed}, Error: failure},
	)
}
