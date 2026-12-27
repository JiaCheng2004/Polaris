package v1

import (
	"fmt"
	"strings"
)

func (e Event) Validate() error {
	v := &validator{}
	e.validate(v, "event")
	return v.err()
}

func (e Event) validate(v *validator, path string) {
	if e.ProtocolVersion != Version {
		v.add(path+".protocol_version", "invalid_version", "must equal "+Version)
	}
	requireName(v, path+".id", e.ID)
	if !validEventType(e.Type) {
		v.add(path+".type", "invalid_enum", "unknown event type")
	}
	if e.Timestamp.IsZero() {
		v.add(path+".timestamp", "required", "must not be zero")
	}
	requireName(v, path+".interaction_id", e.InteractionID)
	if e.OutputIndex < 0 || e.ContentIndex < 0 || e.ToolCallIndex < 0 {
		v.add(path, "out_of_range", "event indexes cannot be negative")
	}
	if output, content, call := e.indexes(); e.OutputIndex != 0 && !output || e.ContentIndex != 0 && !content || e.ToolCallIndex != 0 && !call {
		v.add(path, "unexpected_index", "event has an index that does not belong to its type")
	}
	payloadCount := countNonNil(e.State, e.Item, e.Part, e.Delta, e.BlobDelta, e.Continuation, e.Usage, e.Warning, e.Error, e.Extension)

	switch e.Type {
	case EventInteractionCreated:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventState(v, path, e.State, InteractionStatusCreated)
		if e.State != nil {
			if e.Provider != "" && e.Provider != e.State.ResolvedProvider {
				v.add(path+".provider", "identity_mismatch", "must match state.resolved_provider")
			}
			if e.Model != "" && e.Model != e.State.ResolvedModel {
				v.add(path+".model", "identity_mismatch", "must match state.resolved_model")
			}
		}
	case EventInteractionQueued:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventState(v, path, e.State, InteractionStatusQueued)
	case EventInteractionInProgress:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventState(v, path, e.State, InteractionStatusInProgress)
	case EventInteractionRequiresAction:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventState(v, path, e.State, InteractionStatusRequiresAction)
	case EventInteractionCompleted:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventState(v, path, e.State, InteractionStatusCompleted)
	case EventInteractionIncomplete:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventState(v, path, e.State, InteractionStatusIncomplete)
	case EventInteractionFailed:
		requirePayloadCount(v, path, payloadCount, 2)
		requireEventState(v, path, e.State, InteractionStatusFailed)
		if e.Error == nil {
			v.add(path+".error", "required", "failed event requires an error")
		}
	case EventInteractionCancelled:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventState(v, path, e.State, InteractionStatusCancelled)
	case EventOutputItemAdded:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventItem(v, path, e, true, "")
	case EventOutputItemCompleted:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventItem(v, path, e, e.Item != nil && e.Item.Status == ItemStatusIncomplete, "")
	case EventContentPartAdded, EventContentPartCompleted:
		requirePayloadCount(v, path, payloadCount, 1)
		if e.Part == nil {
			v.add(path+".part", "required", "content event requires a part")
		} else {
			e.Part.validate(v, path+".part")
		}
		requireName(v, path+".item_id", e.ItemID)
	case EventTextDelta, EventRefusalDelta, EventReasoningSummaryDelta, EventFunctionArgumentsDelta:
		requirePayloadCount(v, path, payloadCount, 1)
		if e.Delta == nil {
			v.add(path+".delta", "required", "delta event requires a string payload")
		}
		requireName(v, path+".item_id", e.ItemID)
	case EventAudioDelta:
		requirePayloadCount(v, path, payloadCount, 1)
		if e.BlobDelta == nil {
			v.add(path+".blob_delta", "required", "audio delta requires a blob delta")
		} else if len(e.BlobDelta.Data) == 0 {
			v.add(path+".blob_delta.data", "required", "audio delta data must not be empty")
		}
		requireName(v, path+".item_id", e.ItemID)
	case EventMCPToolsListed:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventItem(v, path, e, false, ItemTypeMCPListTools)
	case EventMCPApprovalRequested:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventItem(v, path, e, false, ItemTypeMCPApprovalRequest)
	case EventMCPApprovalResolved:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventItem(v, path, e, false, ItemTypeMCPApprovalResponse)
	case EventMCPCallStarted, EventMCPCallCompleted, EventMCPCallFailed:
		requirePayloadCount(v, path, payloadCount, 1)
		requireEventItem(v, path, e, e.Type == EventMCPCallStarted, ItemTypeMCPCall)
	case EventContinuationUpdated:
		requirePayloadCount(v, path, payloadCount, 1)
		if e.Continuation == nil {
			v.add(path+".continuation", "required", "continuation event requires a continuation")
		} else {
			e.Continuation.validate(v, path+".continuation")
		}
	case EventUsageDelta, EventUsageFinal:
		requirePayloadCount(v, path, payloadCount, 1)
		if e.Usage == nil {
			v.add(path+".usage", "required", "usage event requires a usage report")
		} else {
			e.Usage.validate(v, path+".usage")
		}
	case EventWarning:
		requirePayloadCount(v, path, payloadCount, 1)
		if e.Warning == nil {
			v.add(path+".warning", "required", "warning event requires a warning")
		} else {
			e.Warning.validate(v, path+".warning")
		}
	case EventProviderExtension:
		requirePayloadCount(v, path, payloadCount, 1)
		if e.Extension == nil {
			v.add(path+".extension", "required", "extension event requires a provider extension")
		} else {
			e.Extension.validate(v, path+".extension")
		}
	case EventError:
		requirePayloadCount(v, path, payloadCount, 1)
		if e.Error == nil {
			v.add(path+".error", "required", "error event requires an error")
		}
	}
	if e.State != nil {
		e.State.validate(v, path+".state")
	}
	if e.Error != nil {
		e.Error.validate(v, path+".error")
	}
}

func (s InteractionState) validate(v *validator, path string) {
	if !validInteractionStatus(s.Status) {
		v.add(path+".status", "invalid_enum", "unknown interaction status")
	}
	if s.Status == InteractionStatusCreated {
		if strings.TrimSpace(s.RequestedModel) == "" || strings.TrimSpace(s.ResolvedModel) == "" {
			v.add(path, "required", "created state requires requested and resolved models")
		}
		requireName(v, path+".resolved_provider", s.ResolvedProvider)
		if s.CreatedAt.IsZero() {
			v.add(path+".created_at", "required", "created state requires created_at")
		}
	}
	if s.Status == InteractionStatusIncomplete {
		if s.Incomplete == nil || strings.TrimSpace(s.Incomplete.Reason) == "" {
			v.add(path+".incomplete_details", "required", "incomplete state requires details")
		}
	} else if s.Incomplete != nil {
		v.add(path+".incomplete_details", "forbidden", "details are only valid for incomplete status")
	}
}

func requirePayloadCount(v *validator, path string, actual, expected int) {
	if actual != expected {
		v.add(path, "payload_mismatch", fmt.Sprintf("event requires %d payload field(s), got %d", expected, actual))
	}
}

func requireEventState(v *validator, path string, state *InteractionState, expected InteractionStatus) {
	if state == nil {
		v.add(path+".state", "required", "lifecycle event requires state")
		return
	}
	if state.Status != expected {
		v.add(path+".state.status", "status_mismatch", "state status does not match event type")
	}
}

func requireEventItem(v *validator, path string, event Event, partial bool, expected ItemType) {
	if event.Item == nil {
		v.add(path+".item", "required", "item event requires an item")
		return
	}
	event.Item.validate(v, path+".item", partial)
	if event.ItemID == "" || event.ItemID != event.Item.ID {
		v.add(path+".item_id", "id_mismatch", "item_id must match item.id")
	}
	if expected != "" && event.Item.Type != expected {
		v.add(path+".item.type", "type_mismatch", "item type does not match event type")
	}
}

func validEventType(kind EventType) bool {
	switch kind {
	case EventInteractionCreated, EventInteractionQueued, EventInteractionInProgress,
		EventInteractionRequiresAction, EventInteractionCompleted, EventInteractionIncomplete,
		EventInteractionFailed, EventInteractionCancelled, EventOutputItemAdded,
		EventOutputItemCompleted, EventContentPartAdded, EventContentPartCompleted,
		EventTextDelta, EventRefusalDelta, EventReasoningSummaryDelta,
		EventFunctionArgumentsDelta, EventAudioDelta, EventMCPToolsListed,
		EventMCPApprovalRequested, EventMCPApprovalResolved, EventMCPCallStarted,
		EventMCPCallCompleted, EventMCPCallFailed, EventContinuationUpdated,
		EventUsageDelta, EventUsageFinal, EventWarning, EventProviderExtension, EventError:
		return true
	default:
		return false
	}
}
