package v1

import (
	"encoding/json"
	"time"
)

type EventType string

const (
	EventInteractionCreated        EventType = "interaction.created"
	EventInteractionQueued         EventType = "interaction.queued"
	EventInteractionInProgress     EventType = "interaction.in_progress"
	EventInteractionRequiresAction EventType = "interaction.requires_action"
	EventInteractionCompleted      EventType = "interaction.completed"
	EventInteractionIncomplete     EventType = "interaction.incomplete"
	EventInteractionFailed         EventType = "interaction.failed"
	EventInteractionCancelled      EventType = "interaction.cancelled"

	EventOutputItemAdded      EventType = "output_item.added"
	EventOutputItemCompleted  EventType = "output_item.completed"
	EventContentPartAdded     EventType = "content_part.added"
	EventContentPartCompleted EventType = "content_part.completed"

	EventTextDelta              EventType = "text.delta"
	EventRefusalDelta           EventType = "refusal.delta"
	EventReasoningSummaryDelta  EventType = "reasoning_summary.delta"
	EventFunctionArgumentsDelta EventType = "function_arguments.delta"
	EventAudioDelta             EventType = "audio.delta"

	EventMCPToolsListed       EventType = "mcp.tools.listed"
	EventMCPApprovalRequested EventType = "mcp.approval.requested"
	EventMCPApprovalResolved  EventType = "mcp.approval.resolved"
	EventMCPCallStarted       EventType = "mcp.call.started"
	EventMCPCallCompleted     EventType = "mcp.call.completed"
	EventMCPCallFailed        EventType = "mcp.call.failed"

	EventContinuationUpdated EventType = "continuation.updated"
	EventUsageDelta          EventType = "usage.delta"
	EventUsageFinal          EventType = "usage.final"
	EventWarning             EventType = "warning"
	EventProviderExtension   EventType = "provider_extension"
	EventError               EventType = "error"
)

type InteractionState struct {
	Status           InteractionStatus  `json:"status"`
	RequestedModel   string             `json:"requested_model,omitempty"`
	ResolvedProvider string             `json:"resolved_provider,omitempty"`
	ResolvedModel    string             `json:"resolved_model,omitempty"`
	CreatedAt        time.Time          `json:"created_at,omitzero"`
	Incomplete       *IncompleteDetails `json:"incomplete_details,omitempty"`
}

type BlobDelta struct {
	Sequence  uint64 `json:"sequence"`
	Data      []byte `json:"data"`
	MediaType string `json:"media_type,omitempty"`
}

type Event struct {
	ProtocolVersion string             `json:"protocol_version"`
	ID              string             `json:"id"`
	Sequence        uint64             `json:"sequence"`
	Type            EventType          `json:"type"`
	Timestamp       time.Time          `json:"timestamp"`
	InteractionID   string             `json:"interaction_id"`
	StepID          string             `json:"step_id,omitempty"`
	ItemID          string             `json:"item_id,omitempty"`
	OutputIndex     int                `json:"output_index,omitempty"`
	ContentIndex    int                `json:"content_index,omitempty"`
	ToolCallIndex   int                `json:"tool_call_index,omitempty"`
	Provider        string             `json:"provider,omitempty"`
	Model           string             `json:"model,omitempty"`
	State           *InteractionState  `json:"state,omitempty"`
	Item            *Item              `json:"item,omitempty"`
	Part            *ContentPart       `json:"part,omitempty"`
	Delta           *string            `json:"delta,omitempty"`
	BlobDelta       *BlobDelta         `json:"blob_delta,omitempty"`
	Continuation    *Continuation      `json:"continuation,omitempty"`
	Usage           *UsageReport       `json:"usage,omitempty"`
	Warning         *Warning           `json:"warning,omitempty"`
	Error           *ProtocolError     `json:"error,omitempty"`
	Extension       *ProviderExtension `json:"extension,omitempty"`
}

// indexes reports which indexes belong to the type of the event.
func (e Event) indexes() (output, content, call bool) {
	payload, _ := e.payload()
	call = e.Type == EventFunctionArgumentsDelta
	content = payload == "part" || payload == "delta" && !call || payload == "blob_delta"
	return payload == "item" || content || call, content, call
}

// MarshalJSON writes the indexes that belong to the type of the event even if they are
// zero, so that a reader needs to know no default for them.
func (e Event) MarshalJSON() ([]byte, error) {
	type plain Event
	wire := struct {
		plain
		OutputIndex   *int `json:"output_index,omitempty"`
		ContentIndex  *int `json:"content_index,omitempty"`
		ToolCallIndex *int `json:"tool_call_index,omitempty"`
	}{plain: plain(e)}

	output, content, call := e.indexes()
	if e.OutputIndex != 0 || output {
		wire.OutputIndex = &e.OutputIndex
	}
	if e.ContentIndex != 0 || content {
		wire.ContentIndex = &e.ContentIndex
	}
	if e.ToolCallIndex != 0 || call {
		wire.ToolCallIndex = &e.ToolCallIndex
	}
	return json.Marshal(wire)
}
