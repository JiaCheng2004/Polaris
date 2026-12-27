package v1

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Reducer folds the events of a stream into the response that they describe.
type Reducer struct {
	response     InteractionResponse
	itemIndexes  map[string]int
	nextSequence uint64
	started      bool
	terminal     bool
	usageFinal   bool
}

func NewReducer() *Reducer {
	return &Reducer{
		response: InteractionResponse{
			ProtocolVersion: Version,
			Usage:           UsageReport{Completeness: UsageCompletenessComplete},
		},
		itemIndexes: make(map[string]int),
	}
}

func (r *Reducer) Apply(event Event) error {
	if err := event.Validate(); err != nil {
		return fmt.Errorf("reduce event %d: %w", event.Sequence, err)
	}
	if event.Sequence != r.nextSequence {
		return fmt.Errorf("reduce event %d: expected sequence %d", event.Sequence, r.nextSequence)
	}
	if r.terminal {
		return fmt.Errorf("reduce event %d: event follows terminal state", event.Sequence)
	}
	if !r.started && event.Type != EventInteractionCreated {
		return fmt.Errorf("reduce event %d: first event must be %s", event.Sequence, EventInteractionCreated)
	}
	if r.started && event.Type == EventInteractionCreated {
		return fmt.Errorf("reduce event %d: interaction was already created", event.Sequence)
	}
	if r.started && event.InteractionID != r.response.ID {
		return fmt.Errorf("reduce event %d: interaction id changed from %s to %s", event.Sequence, r.response.ID, event.InteractionID)
	}
	if r.started && event.Provider != "" && event.Provider != r.response.ResolvedProvider {
		return fmt.Errorf("reduce event %d: provider changed from %s to %s", event.Sequence, r.response.ResolvedProvider, event.Provider)
	}
	if r.started && event.Model != "" && event.Model != r.response.ResolvedModel {
		return fmt.Errorf("reduce event %d: model changed from %s to %s", event.Sequence, r.response.ResolvedModel, event.Model)
	}

	if err := r.apply(event); err != nil {
		return fmt.Errorf("reduce event %d (%s): %w", event.Sequence, event.Type, err)
	}
	r.nextSequence++
	return nil
}

func (r *Reducer) apply(event Event) error {
	switch event.Type {
	case EventInteractionCreated:
		r.started = true
		r.response.ID = event.InteractionID
		r.response.Status = event.State.Status
		r.response.CreatedAt = event.State.CreatedAt
		r.response.RequestedModel = event.State.RequestedModel
		r.response.ResolvedProvider = event.State.ResolvedProvider
		r.response.ResolvedModel = event.State.ResolvedModel
	case EventInteractionQueued, EventInteractionInProgress, EventInteractionRequiresAction,
		EventInteractionCompleted, EventInteractionIncomplete, EventInteractionFailed, EventInteractionCancelled:
		if !validTransition(r.response.Status, event.State.Status) {
			return fmt.Errorf("invalid status transition from %s to %s", r.response.Status, event.State.Status)
		}
		r.response.Status = event.State.Status
		r.response.Incomplete = clone(event.State.Incomplete)
		if event.Type == EventInteractionFailed {
			r.response.Error = clone(event.Error)
		}
		r.finish()
	case EventOutputItemAdded:
		return r.addItem(event)
	case EventOutputItemCompleted:
		return r.completeItem(event)
	case EventContentPartAdded:
		return r.addContentPart(event)
	case EventContentPartCompleted:
		return r.completeContentPart(event)
	case EventTextDelta, EventRefusalDelta, EventReasoningSummaryDelta:
		return r.applyTextDelta(event)
	case EventFunctionArgumentsDelta:
		return r.applyArgumentsDelta(event)
	case EventAudioDelta:
		return r.validateAudioDeltaTarget(event)
	case EventMCPToolsListed, EventMCPApprovalRequested, EventMCPApprovalResolved,
		EventMCPCallStarted, EventMCPCallCompleted, EventMCPCallFailed:
		return r.upsertItem(event)
	case EventContinuationUpdated:
		continuation := *event.Continuation
		continuation.RequiredFor = append([]string(nil), event.Continuation.RequiredFor...)
		r.response.Continuation = &continuation
	case EventUsageDelta:
		if r.usageFinal {
			return errors.New("usage delta follows final usage")
		}
		merged, err := MergeUsage(r.response.Usage, *event.Usage)
		if err != nil {
			return err
		}
		r.response.Usage = merged
	case EventUsageFinal:
		if r.usageFinal {
			return errors.New("usage final was already received")
		}
		r.response.Usage = clone(*event.Usage)
		r.usageFinal = true
	case EventWarning:
		r.response.Warnings = append(r.response.Warnings, *event.Warning)
	case EventProviderExtension:
		r.response.Extensions = append(r.response.Extensions, clone(*event.Extension))
	case EventError:
		r.response.Error = clone(event.Error)
	}
	return nil
}

// finish ends the interaction if its status is a final one. What a provider had not
// completed when the interaction broke off is incomplete then. The arguments of a
// function call are dropped in that case, because a part of them is not JSON.
func (r *Reducer) finish() {
	r.terminal = r.response.Status.Terminal()
	switch r.response.Status {
	case InteractionStatusIncomplete, InteractionStatusFailed, InteractionStatusCancelled:
	default:
		return
	}
	for index := range r.response.Output {
		item := &r.response.Output[index]
		if item.Status != ItemStatusInProgress {
			continue
		}
		item.Status = ItemStatusIncomplete
		if call := item.FunctionCall; call != nil && !json.Valid(call.Arguments) {
			call.Arguments = nil
		}
	}
}

func (r *Reducer) Result() (*InteractionResponse, error) {
	if !r.started {
		return nil, errors.New("reduce interaction: missing created event")
	}
	if !r.terminal {
		return nil, errors.New("reduce interaction: missing terminal event")
	}
	result := clone(r.response)
	if err := result.Validate(); err != nil {
		return nil, fmt.Errorf("reduce interaction result: %w", err)
	}
	return &result, nil
}

func (r *Reducer) addItem(event Event) error {
	if event.OutputIndex != len(r.response.Output) {
		return fmt.Errorf("output index %d would create a gap; expected %d", event.OutputIndex, len(r.response.Output))
	}
	if _, exists := r.itemIndexes[event.Item.ID]; exists {
		return fmt.Errorf("duplicate item id %s", event.Item.ID)
	}
	item := clone(*event.Item)
	r.itemIndexes[item.ID] = len(r.response.Output)
	r.response.Output = append(r.response.Output, item)
	return nil
}

func (r *Reducer) completeItem(event Event) error {
	index, exists := r.itemIndexes[event.Item.ID]
	if !exists {
		return fmt.Errorf("unknown item id %s", event.Item.ID)
	}
	if index != event.OutputIndex {
		return fmt.Errorf("item %s is at output index %d, not %d", event.Item.ID, index, event.OutputIndex)
	}
	if r.response.Output[index].Type != event.Item.Type {
		return fmt.Errorf("item %s changed type from %s to %s", event.Item.ID, r.response.Output[index].Type, event.Item.Type)
	}
	r.response.Output[index] = clone(*event.Item)
	return nil
}

func (r *Reducer) upsertItem(event Event) error {
	if index, exists := r.itemIndexes[event.Item.ID]; exists {
		if index != event.OutputIndex {
			return fmt.Errorf("item %s is at output index %d, not %d", event.Item.ID, index, event.OutputIndex)
		}
		if r.response.Output[index].Type != event.Item.Type {
			return fmt.Errorf("item %s changed type", event.Item.ID)
		}
		r.response.Output[index] = clone(*event.Item)
		return nil
	}
	return r.addItem(event)
}

func (r *Reducer) addContentPart(event Event) error {
	message, err := r.messageFor(event.ItemID, event.OutputIndex)
	if err != nil {
		return err
	}
	if event.ContentIndex != len(message.Content) {
		return fmt.Errorf("content index %d would create a gap; expected %d", event.ContentIndex, len(message.Content))
	}
	message.Content = append(message.Content, clone(*event.Part))
	return nil
}

func (r *Reducer) completeContentPart(event Event) error {
	message, err := r.messageFor(event.ItemID, event.OutputIndex)
	if err != nil {
		return err
	}
	if event.ContentIndex >= len(message.Content) {
		return fmt.Errorf("unknown content index %d", event.ContentIndex)
	}
	if message.Content[event.ContentIndex].Type != event.Part.Type {
		return fmt.Errorf("content part %d changed type", event.ContentIndex)
	}
	message.Content[event.ContentIndex] = clone(*event.Part)
	return nil
}

func (r *Reducer) applyTextDelta(event Event) error {
	message, err := r.messageFor(event.ItemID, event.OutputIndex)
	if err != nil {
		return err
	}
	if event.ContentIndex >= len(message.Content) {
		return fmt.Errorf("unknown content index %d", event.ContentIndex)
	}
	part := &message.Content[event.ContentIndex]
	expected := ContentTypeOutputText
	switch event.Type {
	case EventRefusalDelta:
		expected = ContentTypeRefusal
	case EventReasoningSummaryDelta:
		expected = ContentTypeReasoningSummary
	}
	if part.Type != expected || part.Text == nil {
		return fmt.Errorf("content part %d is %s, expected %s", event.ContentIndex, part.Type, expected)
	}
	*part.Text += *event.Delta
	return nil
}

func (r *Reducer) applyArgumentsDelta(event Event) error {
	index, exists := r.itemIndexes[event.ItemID]
	if !exists {
		return fmt.Errorf("unknown item id %s", event.ItemID)
	}
	if index != event.OutputIndex {
		return fmt.Errorf("item %s is at output index %d, not %d", event.ItemID, index, event.OutputIndex)
	}
	item := &r.response.Output[index]
	if item.Type != ItemTypeFunctionCall || item.FunctionCall == nil {
		return fmt.Errorf("item %s is not a function call", event.ItemID)
	}
	if item.FunctionCall.Index != event.ToolCallIndex {
		return fmt.Errorf("function call index is %d, not %d", item.FunctionCall.Index, event.ToolCallIndex)
	}
	item.FunctionCall.Arguments = append(item.FunctionCall.Arguments, (*event.Delta)...)
	return nil
}

func (r *Reducer) validateAudioDeltaTarget(event Event) error {
	message, err := r.messageFor(event.ItemID, event.OutputIndex)
	if err != nil {
		return err
	}
	if event.ContentIndex >= len(message.Content) || message.Content[event.ContentIndex].Type != ContentTypeOutputAudio {
		return fmt.Errorf("content part %d is not output audio", event.ContentIndex)
	}
	return nil
}

func (r *Reducer) messageFor(itemID string, outputIndex int) (*Message, error) {
	index, exists := r.itemIndexes[itemID]
	if !exists {
		return nil, fmt.Errorf("unknown item id %s", itemID)
	}
	if index != outputIndex {
		return nil, fmt.Errorf("item %s is at output index %d, not %d", itemID, index, outputIndex)
	}
	item := &r.response.Output[index]
	if item.Type != ItemTypeMessage || item.Message == nil {
		return nil, fmt.Errorf("item %s is not a message", itemID)
	}
	return item.Message, nil
}

func validTransition(from, to InteractionStatus) bool {
	switch from {
	case InteractionStatusCreated:
		return to == InteractionStatusQueued || to == InteractionStatusInProgress || to.Terminal()
	case InteractionStatusQueued:
		return to == InteractionStatusInProgress || to.Terminal()
	case InteractionStatusInProgress:
		return to.Terminal()
	default:
		return false
	}
}
