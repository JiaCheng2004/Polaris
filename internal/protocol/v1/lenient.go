package v1

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// The functions in this file read what a gateway sent to a client. The gateway
// may be newer than the client, so object members, event types, item types,
// content types and enum values that this package does not know are accepted.
// Data that a caller could not use safely is still an error, such as a known
// item type without its payload. Requests must never be read this way.

// received is a value that clients receive from a gateway.
type received interface {
	Event | InteractionResponse
	checkUsable() error
}

// DecodeLenient decodes a value from a gateway that may be newer than this
// package.
func DecodeLenient[T received](data []byte) (T, error) {
	var value T
	err := json.Unmarshal(data, &value)
	if err == nil {
		err = value.checkUsable()
	}
	if err != nil {
		var none T
		return none, fmt.Errorf("decode protocol %s value: %w", Version, err)
	}
	return value, nil
}

func (r InteractionResponse) checkUsable() error {
	if r.ID == "" || r.Status == "" {
		return errors.New("interaction response requires id and status")
	}
	for index, item := range r.Output {
		if err := item.checkUsable(); err != nil {
			return fmt.Errorf("output[%d]: %w", index, err)
		}
	}
	return nil
}

func (e Event) checkUsable() error {
	if e.Type == "" {
		return errors.New("event requires a type")
	}
	if e.OutputIndex < 0 || e.ContentIndex < 0 || e.ToolCallIndex < 0 {
		return fmt.Errorf("event %s has a negative index", e.Type)
	}
	name, payload := e.payload()
	switch {
	case name != "" && isNil(payload):
		return fmt.Errorf("event %s requires %s", e.Type, name)
	case name == "state":
		return e.checkState()
	case name == "item":
		return e.Item.checkUsable()
	case name == "part":
		return e.Part.checkUsable()
	default:
		return nil
	}
}

func (e Event) checkState() error {
	switch {
	case string(e.Type) != "interaction."+string(e.State.Status):
		return fmt.Errorf("event %s has status %q", e.Type, e.State.Status)
	case e.InteractionID == "":
		return fmt.Errorf("event %s requires interaction_id", e.Type)
	case e.Type == EventInteractionFailed && e.Error == nil:
		return fmt.Errorf("event %s requires error", e.Type)
	default:
		return nil
	}
}

// payload returns the member that every event of this type must have. The name
// is empty for an unknown type.
func (e Event) payload() (name string, value any) {
	switch e.Type {
	case EventInteractionCreated, EventInteractionQueued, EventInteractionInProgress,
		EventInteractionRequiresAction, EventInteractionCompleted, EventInteractionIncomplete,
		EventInteractionFailed, EventInteractionCancelled:
		return "state", e.State
	case EventOutputItemAdded, EventOutputItemCompleted, EventMCPToolsListed,
		EventMCPApprovalRequested, EventMCPApprovalResolved, EventMCPCallStarted,
		EventMCPCallCompleted, EventMCPCallFailed:
		return "item", e.Item
	case EventContentPartAdded, EventContentPartCompleted:
		return "part", e.Part
	case EventTextDelta, EventRefusalDelta, EventReasoningSummaryDelta, EventFunctionArgumentsDelta:
		return "delta", e.Delta
	case EventAudioDelta:
		return "blob_delta", e.BlobDelta
	case EventContinuationUpdated:
		return "continuation", e.Continuation
	case EventUsageDelta, EventUsageFinal:
		return "usage", e.Usage
	case EventWarning:
		return "warning", e.Warning
	case EventProviderExtension:
		return "extension", e.Extension
	case EventError:
		return "error", e.Error
	default:
		return "", nil
	}
}

func (i Item) checkUsable() error {
	if i.Type == "" {
		return errors.New("item requires a type")
	}
	if payload, known := i.payload(); known && isNil(payload) {
		return fmt.Errorf("item of type %s has no payload", i.Type)
	}
	for index, part := range i.contentParts() {
		if err := part.checkUsable(); err != nil {
			return fmt.Errorf("content[%d]: %w", index, err)
		}
	}
	return nil
}

// payload returns the member that every item of this type must have.
func (i Item) payload() (value any, known bool) {
	switch i.Type {
	case ItemTypeMessage:
		return i.Message, true
	case ItemTypeFunctionCall:
		return i.FunctionCall, true
	case ItemTypeFunctionResult:
		return i.FunctionResult, true
	case ItemTypeMCPListTools:
		return i.MCPListTools, true
	case ItemTypeMCPApprovalRequest:
		return i.MCPApprovalRequest, true
	case ItemTypeMCPApprovalResponse:
		return i.MCPApprovalResponse, true
	case ItemTypeMCPCall:
		return i.MCPCall, true
	case ItemTypeHostedToolCall:
		return i.HostedToolCall, true
	case ItemTypeHostedToolResult:
		return i.HostedToolResult, true
	case ItemTypeComputerAction:
		return i.ComputerAction, true
	case ItemTypeComputerResult:
		return i.ComputerResult, true
	case ItemTypeCodeExecution:
		return i.CodeExecution, true
	case ItemTypeCodeResult:
		return i.CodeResult, true
	case ItemTypeProviderExtension:
		return i.ProviderExtension, true
	default:
		return nil, false
	}
}

// contentParts returns the content of the item types that carry any.
func (i Item) contentParts() []ContentPart {
	switch {
	case i.Message != nil:
		return i.Message.Content
	case i.FunctionResult != nil:
		return i.FunctionResult.Content
	case i.MCPCall != nil:
		return i.MCPCall.Output
	case i.HostedToolResult != nil:
		return i.HostedToolResult.Content
	case i.ComputerResult != nil:
		return i.ComputerResult.Content
	default:
		return nil
	}
}

func (p ContentPart) checkUsable() error {
	if p.Type == "" {
		return errors.New("content part requires a type")
	}
	if payload, known := p.payload(); known && isNil(payload) {
		return fmt.Errorf("content part of type %s has no payload", p.Type)
	}
	return nil
}

// payload returns the member that every content part of this type must have.
func (p ContentPart) payload() (value any, known bool) {
	switch p.Type {
	case ContentTypeInputText, ContentTypeOutputText, ContentTypeRefusal, ContentTypeReasoningSummary:
		return p.Text, true
	case ContentTypeInputImage, ContentTypeOutputImage, ContentTypeInputAudio, ContentTypeOutputAudio,
		ContentTypeInputVideo, ContentTypeOutputVideo, ContentTypeInputFile:
		return p.Blob, true
	case ContentTypeCitation:
		return p.Citation, true
	case ContentTypeAnnotation:
		return p.Annotation, true
	case ContentTypeSafetyResult:
		return p.Safety, true
	case ContentTypeProviderExtension:
		return p.Extension, true
	default:
		return nil, false
	}
}

// ApplyLenient adds an event from [DecodeLenient] to the result. The order of
// known events is checked as in Apply. An event of unknown type never fails: it
// advances the sequence, and an item it carries is kept so that later output
// indexes still match.
func (r *Reducer) ApplyLenient(event Event) error {
	if err := r.applyLenient(event); err != nil {
		return fmt.Errorf("reduce event %d (%s): %w", event.Sequence, event.Type, err)
	}
	r.nextSequence++
	return nil
}

func (r *Reducer) applyLenient(event Event) error {
	switch {
	case event.Sequence != r.nextSequence:
		return fmt.Errorf("expected sequence %d", r.nextSequence)
	case !validEventType(event.Type):
		r.keepUnknownItem(event)
		return nil
	case r.terminal:
		return errors.New("event follows terminal state")
	case r.started == (event.Type == EventInteractionCreated):
		return fmt.Errorf("%s must be the first event and must not repeat", EventInteractionCreated)
	case r.started && strings.HasPrefix(string(event.Type), "interaction."):
		r.setState(event)
		return nil
	case r.changesUnknownContent(event):
		return nil
	case event.Type == EventOutputItemCompleted:
		// The item may have been opened by an event of unknown type.
		return r.upsertItem(event)
	case event.Type == EventUsageDelta && !r.usageFinal:
		r.addUsage(*event.Usage)
		return nil
	default:
		return r.apply(event)
	}
}

func (r *Reducer) setState(event Event) {
	r.response.Status = event.State.Status
	r.response.Incomplete = clone(event.State.Incomplete)
	if event.Error != nil {
		r.response.Error = clone(event.Error)
	}
	r.finish()
}

func (r *Reducer) keepUnknownItem(event Event) {
	if !r.started || r.terminal || event.Item == nil || event.Item.ID == "" || event.Item.checkUsable() != nil {
		return
	}
	// An item that does not fit the output so far follows rules this package does
	// not know. It is left out.
	_ = r.upsertItem(event)
}

// changesUnknownContent reports whether the event changes the inside of an item
// or content part whose type this package does not know. Such a change cannot be
// reduced; the completed item or part replaces the whole value later.
func (r *Reducer) changesUnknownContent(event Event) bool {
	index, exists := r.itemIndexes[event.ItemID]
	if !exists || event.Item != nil {
		return false
	}
	item := r.response.Output[index]
	if !validItemType(item.Type) {
		return true
	}
	isDelta := event.Delta != nil || event.BlobDelta != nil
	if !isDelta || item.Message == nil || event.ContentIndex >= len(item.Message.Content) {
		return false
	}
	return !validContentType(item.Message.Content[event.ContentIndex].Type)
}

// addUsage appends the records it cannot merge, for example because their unit
// is unknown. Records are additive, so the totals stay correct.
func (r *Reducer) addUsage(delta UsageReport) {
	merged, err := MergeUsage(r.response.Usage, delta)
	if err != nil {
		merged = clone(r.response.Usage)
		merged.Records = append(merged.Records, delta.Records...)
	}
	r.response.Usage = merged
}

// LenientResult returns the response built by ApplyLenient. It reports false
// until the stream has reached a terminal state.
func (r *Reducer) LenientResult() (*InteractionResponse, bool) {
	if !r.terminal {
		return nil, false
	}
	result := clone(r.response)
	return &result, true
}
