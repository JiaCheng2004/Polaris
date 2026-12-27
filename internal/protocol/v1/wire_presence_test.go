package v1

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRequiredZeroValueFieldsArePresenceAware(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		field          string
		valid          string
		missing        string
		null           string
		newDestination func() interface{ Validate() error }
	}{
		{
			name:    "event sequence",
			field:   "sequence",
			valid:   `{"protocol_version":"v1","id":"evt_1","sequence":0,"type":"warning","timestamp":"2026-07-11T12:00:00Z","interaction_id":"int_1","warning":{"code":"wire_presence","message":"test"}}`,
			missing: `{"protocol_version":"v1","id":"evt_1","type":"warning","timestamp":"2026-07-11T12:00:00Z","interaction_id":"int_1","warning":{"code":"wire_presence","message":"test"}}`,
			null:    `{"protocol_version":"v1","id":"evt_1","sequence":null,"type":"warning","timestamp":"2026-07-11T12:00:00Z","interaction_id":"int_1","warning":{"code":"wire_presence","message":"test"}}`,
			newDestination: func() interface{ Validate() error } {
				return &Event{}
			},
		},
		{
			name:    "blob delta sequence",
			field:   "sequence",
			valid:   `{"protocol_version":"v1","id":"evt_2","sequence":0,"type":"audio.delta","timestamp":"2026-07-11T12:00:00Z","interaction_id":"int_1","item_id":"item_1","blob_delta":{"sequence":0,"data":"aA=="}}`,
			missing: `{"protocol_version":"v1","id":"evt_2","sequence":0,"type":"audio.delta","timestamp":"2026-07-11T12:00:00Z","interaction_id":"int_1","item_id":"item_1","blob_delta":{"data":"aA=="}}`,
			null:    `{"protocol_version":"v1","id":"evt_2","sequence":0,"type":"audio.delta","timestamp":"2026-07-11T12:00:00Z","interaction_id":"int_1","item_id":"item_1","blob_delta":{"sequence":null,"data":"aA=="}}`,
			newDestination: func() interface{ Validate() error } {
				return &Event{}
			},
		},
		{
			name:    "function call index",
			field:   "index",
			valid:   `{"id":"item_1","type":"function_call","function_call":{"call_id":"call_1","index":0,"name":"lookup","arguments":{}}}`,
			missing: `{"id":"item_1","type":"function_call","function_call":{"call_id":"call_1","name":"lookup","arguments":{}}}`,
			null:    `{"id":"item_1","type":"function_call","function_call":{"call_id":"call_1","index":null,"name":"lookup","arguments":{}}}`,
			newDestination: func() interface{ Validate() error } {
				return &Item{}
			},
		},
		{
			name:    "MCP approval decision",
			field:   "approved",
			valid:   `{"id":"item_1","type":"mcp_approval_response","mcp_approval_response":{"approval_id":"approval_1","approved":false,"reason":"denied"}}`,
			missing: `{"id":"item_1","type":"mcp_approval_response","mcp_approval_response":{"approval_id":"approval_1","reason":"denied"}}`,
			null:    `{"id":"item_1","type":"mcp_approval_response","mcp_approval_response":{"approval_id":"approval_1","approved":null,"reason":"denied"}}`,
			newDestination: func() interface{ Validate() error } {
				return &Item{}
			},
		},
		{
			name:    "usage billable decision",
			field:   "billable",
			valid:   `{"records":[{"dimension":"requests","quantity":"0","unit":"request","billable":false,"source":"measured"}],"completeness":"complete"}`,
			missing: `{"records":[{"dimension":"requests","quantity":"0","unit":"request","source":"measured"}],"completeness":"complete"}`,
			null:    `{"records":[{"dimension":"requests","quantity":"0","unit":"request","billable":null,"source":"measured"}],"completeness":"complete"}`,
			newDestination: func() interface{ Validate() error } {
				return &UsageReport{}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if err := decodeStrict([]byte(test.valid), test.newDestination()); err != nil {
				t.Fatalf("DecodeStrict(explicit zero value) error = %v", err)
			}
			if err := decodeStrict([]byte(test.missing), test.newDestination()); err == nil ||
				!strings.Contains(err.Error(), test.field+`" is required`) {
				t.Fatalf("DecodeStrict(missing %s) error = %v", test.field, err)
			}
			if err := decodeStrict([]byte(test.null), test.newDestination()); err == nil ||
				!strings.Contains(err.Error(), test.field+`" is required`) {
				t.Fatalf("DecodeStrict(null %s) error = %v", test.field, err)
			}

			// Ordinary JSON decoding uses the same presence-aware wire contract;
			// callers cannot accidentally bypass the check by omitting Validate.
			if err := json.Unmarshal([]byte(test.missing), test.newDestination()); err == nil {
				t.Fatalf("json.Unmarshal(missing %s) unexpectedly succeeded", test.field)
			}
		})
	}
}

func TestDecodingReplacesTheWholeValue(t *testing.T) {
	t.Parallel()

	checkReplaced(t, Event{ID: "old", Warning: &Warning{Code: "old"}}, `{"sequence":1}`)
	checkReplaced(t, BlobDelta{Data: []byte("old")}, `{"sequence":1}`)
	checkReplaced(t, FunctionCall{Name: "old", Arguments: json.RawMessage(`{}`)}, `{"index":1}`)
	checkReplaced(t, MCPApprovalResponse{ApprovalID: "old", Reason: "old"}, `{"approved":true}`)
	checkReplaced(t, UsageRecord{Dimension: UsageDimensionRequests, Quantity: "1"}, `{"billable":true}`)
}

func checkReplaced[T any](t *testing.T, used T, document string) {
	t.Helper()
	var fresh T
	if err := errors.Join(json.Unmarshal([]byte(document), &fresh), json.Unmarshal([]byte(document), &used)); err != nil {
		t.Error(err)
	}
	if !reflect.DeepEqual(used, fresh) {
		t.Errorf("a used value gives %+v, a new one %+v", used, fresh)
	}
}

func TestRequiredZeroValueFieldsRemainValidProgrammatically(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	warningEvent := Event{
		ProtocolVersion: Version,
		ID:              "evt_1",
		Sequence:        0,
		Type:            EventWarning,
		Timestamp:       now,
		InteractionID:   "int_1",
		Warning:         &Warning{Code: "wire_presence", Message: "test"},
	}
	if err := warningEvent.Validate(); err != nil {
		t.Fatalf("zero-sequence event validation: %v", err)
	}

	audioEvent := Event{
		ProtocolVersion: Version,
		ID:              "evt_2",
		Sequence:        0,
		Type:            EventAudioDelta,
		Timestamp:       now,
		InteractionID:   "int_1",
		ItemID:          "item_1",
		BlobDelta:       &BlobDelta{Sequence: 0, Data: []byte("h")},
	}
	if err := audioEvent.Validate(); err != nil {
		t.Fatalf("zero-sequence blob delta validation: %v", err)
	}

	functionItem := Item{
		ID:   "item_1",
		Type: ItemTypeFunctionCall,
		FunctionCall: &FunctionCall{
			CallID: "call_1", Index: 0, Name: "lookup", Arguments: json.RawMessage(`{}`),
		},
	}
	if err := functionItem.Validate(); err != nil {
		t.Fatalf("zero-index function call validation: %v", err)
	}

	approvalItem := Item{
		ID:   "item_2",
		Type: ItemTypeMCPApprovalResponse,
		MCPApprovalResponse: &MCPApprovalResponse{
			ApprovalID: "approval_1", Approved: false, Reason: "denied",
		},
	}
	if err := approvalItem.Validate(); err != nil {
		t.Fatalf("false MCP approval validation: %v", err)
	}

	usage := UsageReport{
		Records: []UsageRecord{{
			Dimension: UsageDimensionRequests,
			Quantity:  "0",
			Unit:      UsageUnitRequest,
			Billable:  false,
			Source:    UsageSourceMeasured,
		}},
		Completeness: UsageCompletenessComplete,
	}
	if err := usage.Validate(); err != nil {
		t.Fatalf("false billable usage validation: %v", err)
	}
}

func TestPresenceAwareNestedDecodeStillRejectsUnknownFields(t *testing.T) {
	t.Parallel()

	data := []byte(`{"id":"item_1","type":"function_call","function_call":{"call_id":"call_1","index":0,"name":"lookup","arguments":{},"unexpected":true}}`)
	var item Item
	if err := decodeStrict(data, &item); err == nil || !strings.Contains(err.Error(), `"function_call.unexpected" is not supported`) {
		t.Fatalf("DecodeStrict(nested unknown field) error = %v", err)
	}
}

func TestEventsAlwaysHaveTheirIndexes(t *testing.T) {
	t.Parallel()

	text, fragment := "", "a"
	message := &Item{ID: "item_1", Type: ItemTypeMessage, Message: &Message{Role: RoleAssistant, Content: []ContentPart{}}}
	tests := []struct {
		name      string
		event     Event
		want      []string
		unwritten []string
	}{
		{"item", Event{Type: EventOutputItemAdded, Item: message}, []string{"output_index"}, []string{"content_index", "tool_call_index"}},
		{"part", Event{Type: EventContentPartAdded, Part: &ContentPart{Type: ContentTypeOutputText, Text: &text}}, []string{"output_index", "content_index"}, []string{"tool_call_index"}},
		{"text", Event{Type: EventTextDelta, Delta: &fragment}, []string{"output_index", "content_index"}, []string{"tool_call_index"}},
		{"audio", Event{Type: EventAudioDelta, BlobDelta: &BlobDelta{Data: []byte("a")}}, []string{"output_index", "content_index"}, []string{"tool_call_index"}},
		{"arguments", Event{Type: EventFunctionArgumentsDelta, Delta: &fragment}, []string{"output_index", "tool_call_index"}, []string{"content_index"}},
		{"state", Event{Type: EventInteractionInProgress, State: &InteractionState{Status: InteractionStatusInProgress}}, nil, []string{"output_index", "content_index", "tool_call_index", "created_at"}},
	}
	for _, test := range tests {
		encoded, err := json.Marshal(test.event)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range test.want {
			if !strings.Contains(string(encoded), `"`+name+`":0`) {
				t.Errorf("%s: %s is missing in %s", test.name, name, encoded)
			}
		}
		for _, name := range test.unwritten {
			if strings.Contains(string(encoded), name) {
				t.Errorf("%s: unexpected %s in %s", test.name, name, encoded)
			}
		}
	}

	odd := Event{Type: EventInteractionInProgress, OutputIndex: 1, ContentIndex: 2, ToolCallIndex: 3}
	encoded, err := json.Marshal(odd)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Event
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, odd) {
		t.Errorf("event = %+v after a round trip, want %+v", decoded, odd)
	}
	if err := odd.Validate(); err == nil || !strings.Contains(err.Error(), "does not belong to its type") {
		t.Errorf("an event with indexes of other types is valid: %v", err)
	}
}
