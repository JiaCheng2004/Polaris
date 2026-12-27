package v1

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestDecodeLenientIgnoresUnknownMembersAtEveryLevel(t *testing.T) {
	t.Parallel()

	delta := eventWith(4, EventAudioDelta, func(event *Event) {
		event.ItemID = "item_1"
		event.BlobDelta = &BlobDelta{Sequence: 0, Data: []byte("audio")}
	})
	usage := eventWith(5, EventUsageFinal, func(event *Event) {
		event.Usage = &UsageReport{Completeness: UsageCompletenessComplete, Records: []UsageRecord{{
			Dimension: UsageDimensionRequests, Quantity: "1", Unit: UsageUnitRequest, Source: UsageSourceMeasured,
		}}}
	})
	for name, event := range map[string]Event{"blob delta": delta, "usage": usage} {
		assertUnknownMembersIgnored(t, name, event)
	}
	assertUnknownMembersIgnored(t, "response", lenientResponse())
}

func assertUnknownMembersIgnored[T received](t *testing.T, name string, value T) {
	t.Helper()
	original, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	want, err := DecodeLenient[T](original)
	if err != nil {
		t.Fatalf("%s: DecodeLenient(original) error = %v", name, err)
	}
	extended := withUnknownMembers(t, original)
	if strings.Count(string(extended), "future_member") < 2 {
		t.Fatalf("%s: no nested unknown members in %s", name, extended)
	}
	got, err := DecodeLenient[T](extended)
	if err != nil {
		t.Fatalf("%s: DecodeLenient(extended) error = %v", name, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %#v, want %#v", name, got, want)
	}
}

// withUnknownMembers adds a member to every object that the protocol defines.
func withUnknownMembers(t *testing.T, data []byte) []byte {
	t.Helper()
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	var extend func(any)
	extend = func(value any) {
		switch typed := value.(type) {
		case []any:
			for _, element := range typed {
				extend(element)
			}
		case map[string]any:
			for name, member := range typed {
				if name != "arguments" {
					extend(member)
				}
			}
			typed["future_member"] = map[string]any{"nested": []any{1, "two"}}
		}
	}
	extend(value)
	extended, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return extended
}

func lenientResponse() InteractionResponse {
	answer, input := "answer", "tool output"
	return InteractionResponse{
		ProtocolVersion: Version, ID: "int_1", Status: InteractionStatusCompleted, CreatedAt: testEventTime(),
		RequestedModel: "openai/gpt-test", ResolvedProvider: "openai", ResolvedModel: "openai/gpt-test",
		Output: []Item{
			{ID: "message_1", Type: ItemTypeMessage, Message: &Message{Role: RoleAssistant, Content: []ContentPart{{Type: ContentTypeOutputText, Text: &answer}}}},
			{ID: "call_1", Type: ItemTypeFunctionCall, FunctionCall: &FunctionCall{CallID: "call_1", Name: "lookup", Arguments: json.RawMessage(`{"q":"x"}`)}},
			{ID: "approval_1", Type: ItemTypeMCPApprovalResponse, MCPApprovalResponse: &MCPApprovalResponse{ApprovalID: "approval_1"}},
			{ID: "mcp_1", Type: ItemTypeMCPCall, MCPCall: &MCPCall{CallID: "call_2", ServerLabel: "calendar", ToolName: "read", Arguments: json.RawMessage(`{}`), Output: []ContentPart{{Type: ContentTypeInputText, Text: &input}}}},
		},
		Usage: UsageReport{Completeness: UsageCompletenessComplete, Records: []UsageRecord{{
			Dimension: UsageDimensionRequests, Quantity: "1", Unit: UsageUnitRequest, Source: UsageSourceMeasured,
		}}},
	}
}

func TestDecodeLenientKeepsRawMembersUnchanged(t *testing.T) {
	t.Parallel()

	arguments := `{"html":"<b>a & b</b>","id":12345678901234567890}`
	response, err := DecodeLenient[InteractionResponse]([]byte(`{"id":"int_1","status":"completed","output":[
		{"id":"call_1","type":"function_call","function_call":{"call_id":"call_1","index":0,"name":"lookup","new":true,"arguments":` + arguments + `}}
	]}`))
	if err != nil {
		t.Fatalf("DecodeLenient() error = %v", err)
	}
	if got := string(response.Output[0].FunctionCall.Arguments); got != arguments {
		t.Fatalf("arguments = %s, want %s", got, arguments)
	}
}

func TestDecodeLenientAcceptsUnknownKinds(t *testing.T) {
	t.Parallel()

	response, err := DecodeLenient[InteractionResponse]([]byte(`{"protocol_version":"v1","id":"int_1","status":"paused","output":[
		{"id":"item_1","type":"browser_session","browser_session":{"url":"https://example.com"}},
		{"id":"item_2","type":"message","message":{"role":"narrator","content":[{"type":"output_3d","mesh":{}}]}}
	],"usage":{"completeness":"projected","records":[{"dimension":"x","quantity":"1","unit":"credit","billable":true,"source":"oracle"}]}}`))
	if err != nil {
		t.Fatalf("DecodeLenient(response) error = %v", err)
	}
	if response.Status != "paused" || response.Output[0].Type != "browser_session" || response.Output[1].Message.Content[0].Type != "output_3d" {
		t.Fatalf("response = %#v", response)
	}

	event, err := DecodeLenient[Event]([]byte(`{"sequence":7,"type":"browser.navigated","browser":{"url":"https://example.com"}}`))
	if err != nil || event.Type != "browser.navigated" || event.Sequence != 7 {
		t.Fatalf("DecodeLenient(event) = %#v, %v", event, err)
	}
}

func TestDecodeLenientRejectsUnusableValues(t *testing.T) {
	t.Parallel()

	responses := map[string]string{
		"not JSON":          `<html>`,
		"null":              `null`,
		"array":             `[]`,
		"empty object":      `{}`,
		"no status":         `{"id":"int_1"}`,
		"item without type": `{"id":"int_1","status":"completed","output":[{"id":"item_1"}]}`,
		"null item":         `{"id":"int_1","status":"completed","output":[null]}`,
		"message payload":   `{"id":"int_1","status":"completed","output":[{"id":"item_1","type":"message"}]}`,
		"text without text": `{"id":"int_1","status":"completed","output":[{"id":"item_1","type":"message","message":{"content":[{"type":"output_text"}]}}]}`,
		"result content":    `{"id":"int_1","status":"completed","output":[{"id":"item_1","type":"function_result","function_result":{"content":[{"type":"input_file"}]}}]}`,
		"wrong member type": `{"id":"int_1","status":"completed","output":{"id":"item_1"},"future":1}`,
	}
	for name, data := range responses {
		if response, err := DecodeLenient[InteractionResponse]([]byte(data)); err == nil {
			t.Errorf("response %s: accepted as %#v", name, response)
		}
	}

	events := map[string]string{
		"no sequence":       `{"type":"text.delta","delta":"x","future":1}`,
		"no type":           `{"sequence":0}`,
		"delta missing":     `{"sequence":0,"type":"text.delta"}`,
		"delta null":        `{"sequence":0,"type":"text.delta","delta":null}`,
		"state missing":     `{"sequence":0,"type":"interaction.created","interaction_id":"int_1"}`,
		"state mismatch":    `{"sequence":0,"type":"interaction.completed","interaction_id":"int_1","state":{"status":"failed"}}`,
		"no interaction id": `{"sequence":0,"type":"interaction.created","state":{"status":"created"}}`,
		"failed, no error":  `{"sequence":0,"type":"interaction.failed","interaction_id":"int_1","state":{"status":"failed"}}`,
		"item payload":      `{"sequence":0,"type":"output_item.added","item":{"id":"a","type":"message"}}`,
		"part payload":      `{"sequence":0,"type":"content_part.added","part":{"type":"output_audio"}}`,
		"negative index":    `{"sequence":0,"type":"text.delta","delta":"x","content_index":-1}`,
	}
	for name, data := range events {
		if event, err := DecodeLenient[Event]([]byte(data)); err == nil {
			t.Errorf("event %s: accepted as %#v", name, event)
		}
	}
}

func TestDecodeLenientKnowsThePayloadOfEveryKind(t *testing.T) {
	t.Parallel()

	itemTypes := []ItemType{
		ItemTypeMessage, ItemTypeFunctionCall, ItemTypeFunctionResult, ItemTypeMCPListTools, ItemTypeMCPApprovalRequest,
		ItemTypeMCPApprovalResponse, ItemTypeMCPCall, ItemTypeHostedToolCall, ItemTypeHostedToolResult, ItemTypeComputerAction,
		ItemTypeComputerResult, ItemTypeCodeExecution, ItemTypeCodeResult, ItemTypeProviderExtension,
	}
	for _, kind := range itemTypes {
		if (Item{Type: kind}).checkUsable() == nil {
			t.Errorf("item type %s is accepted without a payload", kind)
		}
	}
	contentTypes := []ContentType{
		ContentTypeInputText, ContentTypeOutputText, ContentTypeRefusal, ContentTypeInputImage, ContentTypeOutputImage,
		ContentTypeInputAudio, ContentTypeOutputAudio, ContentTypeInputVideo, ContentTypeOutputVideo, ContentTypeInputFile,
		ContentTypeReasoningSummary, ContentTypeCitation, ContentTypeAnnotation, ContentTypeSafetyResult, ContentTypeProviderExtension,
	}
	for _, kind := range contentTypes {
		if (ContentPart{Type: kind}).checkUsable() == nil {
			t.Errorf("content type %s is accepted without a payload", kind)
		}
	}
	eventTypes := []EventType{
		EventInteractionCreated, EventInteractionQueued, EventInteractionInProgress, EventInteractionRequiresAction,
		EventInteractionCompleted, EventInteractionIncomplete, EventInteractionFailed, EventInteractionCancelled,
		EventOutputItemAdded, EventOutputItemCompleted, EventContentPartAdded, EventContentPartCompleted,
		EventTextDelta, EventRefusalDelta, EventReasoningSummaryDelta, EventFunctionArgumentsDelta, EventAudioDelta,
		EventMCPToolsListed, EventMCPApprovalRequested, EventMCPApprovalResolved, EventMCPCallStarted,
		EventMCPCallCompleted, EventMCPCallFailed, EventContinuationUpdated, EventUsageDelta, EventUsageFinal,
		EventWarning, EventProviderExtension, EventError,
	}
	for _, kind := range eventTypes {
		if (Event{Type: kind}).checkUsable() == nil {
			t.Errorf("event type %s is accepted without a payload", kind)
		}
	}
}

func TestApplyLenientMatchesApplyForKnownStreams(t *testing.T) {
	t.Parallel()

	streams := map[string][]Event{
		"text":     textInteractionEventsFromFragments("Hel", "lo ", "世界"),
		"function": functionInteractionEvents(`{"city":`, `"Paris"}`, `{"city":"Paris"}`),
	}
	for name, events := range streams {
		strict, lenient := NewReducer(), NewReducer()
		for _, event := range events {
			if err := strict.Apply(event); err != nil {
				t.Fatalf("%s: Apply() error = %v", name, err)
			}
			if err := lenient.ApplyLenient(event); err != nil {
				t.Fatalf("%s: ApplyLenient() error = %v", name, err)
			}
		}
		want, err := strict.Result()
		if err != nil {
			t.Fatalf("%s: Result() error = %v", name, err)
		}
		got, ok := lenient.LenientResult()
		if !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %#v (%t), want %#v", name, got, ok, want)
		}
	}
}

func TestApplyLenientReducesStreamOfNewerGateway(t *testing.T) {
	t.Parallel()

	stream := []string{
		`{"sequence":0,"type":"stream.opened","region":"eu"}`,
		`{"sequence":1,"type":"interaction.created","interaction_id":"int_1","state":{"status":"created","resolved_model":"a/b","priority":"high"}}`,
		// A state this package does not know, followed by a repeated known one.
		`{"sequence":2,"type":"interaction.in_progress","interaction_id":"int_1","state":{"status":"in_progress"}}`,
		`{"sequence":3,"type":"interaction.paused","interaction_id":"int_1","state":{"status":"paused"}}`,
		`{"sequence":4,"type":"interaction.in_progress","interaction_id":"int_1","state":{"status":"in_progress"}}`,
		// An unknown item type that receives known and unknown changes.
		`{"sequence":5,"type":"output_item.added","item_id":"plan","item":{"id":"plan","type":"plan","plan":{}}}`,
		`{"sequence":6,"type":"content_part.added","item_id":"plan","part":{"type":"output_text","text":""}}`,
		`{"sequence":7,"type":"text.delta","item_id":"plan","delta":"step 1"}`,
		`{"sequence":8,"type":"plan.revised","item_id":"plan"}`,
		// An unknown event that opens an item, and the known event that completes it.
		`{"sequence":9,"type":"browser.started","item_id":"web","output_index":1,"item":{"id":"web","type":"browser","browser":{}}}`,
		`{"sequence":10,"type":"output_item.completed","item_id":"web","output_index":1,"item":{"id":"web","type":"browser","status":"completed"}}`,
		// A known item with a content part of unknown type next to a known one.
		`{"sequence":11,"type":"output_item.added","item_id":"msg","output_index":2,"item":{"id":"msg","type":"message","message":{"role":"assistant","content":[]}}}`,
		`{"sequence":12,"type":"content_part.added","item_id":"msg","output_index":2,"part":{"type":"output_mesh"}}`,
		`{"sequence":13,"type":"text.delta","item_id":"msg","output_index":2,"delta":"vertices"}`,
		`{"sequence":14,"type":"content_part.added","item_id":"msg","output_index":2,"content_index":1,"part":{"type":"output_text","text":""}}`,
		`{"sequence":15,"type":"text.delta","item_id":"msg","output_index":2,"content_index":1,"delta":"Hello","logprob":-0.1}`,
		`{"sequence":16,"type":"usage.delta","usage":{"completeness":"complete","records":[{"dimension":"credits","quantity":"2","unit":"credit","billable":true,"source":"measured"}]}}`,
		`{"sequence":17,"type":"interaction.completed","interaction_id":"int_1","state":{"status":"completed"}}`,
		`{"sequence":18,"type":"stream.closed"}`,
	}
	reducer := NewReducer()
	for _, data := range stream {
		event, err := DecodeLenient[Event]([]byte(data))
		if err != nil {
			t.Fatalf("DecodeLenient(%s) error = %v", data, err)
		}
		if err := reducer.ApplyLenient(event); err != nil {
			t.Fatalf("ApplyLenient(%s) error = %v", data, err)
		}
	}
	result, ok := reducer.LenientResult()
	if !ok || result.ID != "int_1" || result.Status != InteractionStatusCompleted {
		t.Fatalf("result = %#v, ok = %t", result, ok)
	}
	kinds := []string{}
	for _, item := range result.Output {
		kinds = append(kinds, item.ID+":"+string(item.Type)+":"+string(item.Status))
	}
	if got := strings.Join(kinds, " "); got != "plan:plan: web:browser:completed msg:message:" {
		t.Fatalf("output = %s", got)
	}
	content := result.Output[2].Message.Content
	if len(content) != 2 || content[0].Type != "output_mesh" || *content[1].Text != "Hello" {
		t.Fatalf("message content = %#v", content)
	}
	if len(result.Usage.Records) != 1 || result.Usage.Records[0].Unit != "credit" {
		t.Fatalf("usage = %#v", result.Usage)
	}
}

func TestApplyLenientRejectsBrokenOrder(t *testing.T) {
	t.Parallel()

	created := createdEvent(0)
	inProgress := eventWith(1, EventInteractionInProgress, func(event *Event) {
		event.State = &InteractionState{Status: InteractionStatusInProgress}
	})
	completed := eventWith(1, EventInteractionCompleted, func(event *Event) {
		event.State = &InteractionState{Status: InteractionStatusCompleted}
	})
	first := inProgress
	first.Sequence = 0
	repeated := createdEvent(1)
	gap := inProgress
	gap.Sequence = 2
	late := inProgress
	late.Sequence = 2
	text := "x"
	stray := eventWith(1, EventTextDelta, func(event *Event) { event.ItemID, event.Delta = "missing", &text })
	message := eventWith(1, EventOutputItemAdded, func(event *Event) {
		event.ItemID, event.Item = "msg", &Item{ID: "msg", Type: ItemTypeMessage, Message: &Message{Role: RoleAssistant}}
	})
	early := eventWith(2, EventTextDelta, func(event *Event) { event.ItemID, event.Delta = "msg", &text })
	secondFinal := eventWith(2, EventUsageFinal, func(event *Event) { event.Usage = &UsageReport{} })
	firstFinal := secondFinal
	firstFinal.Sequence = 1

	for name, events := range map[string][]Event{
		"not created first": {first},
		"created twice":     {created, repeated},
		"sequence gap":      {created, gap},
		"after terminal":    {created, completed, late},
		"unknown item id":   {created, stray},
		"unknown content":   {created, message, early},
		"two final usages":  {created, firstFinal, secondFinal},
	} {
		reducer := NewReducer()
		for index, event := range events {
			err := reducer.ApplyLenient(event)
			if last := index == len(events)-1; (err != nil) != last {
				t.Errorf("%s: event %d error = %v", name, index, err)
			}
		}
	}

	unfinished := NewReducer()
	if err := unfinished.ApplyLenient(created); err != nil {
		t.Fatal(err)
	}
	if result, ok := unfinished.LenientResult(); ok {
		t.Fatalf("unfinished stream has result %#v", result)
	}
}

// Such items have no place in the output, which has not begun or is complete.
func TestApplyLenientLeavesOutItemsOutsideOfTheOutput(t *testing.T) {
	t.Parallel()

	unknown := func(sequence int) Event {
		return eventWith(sequence, "browser.started", func(event *Event) { event.ItemID, event.Item = "web", &Item{ID: "web", Type: "browser"} })
	}
	completed := eventWith(2, EventInteractionIncomplete, func(event *Event) {
		event.State = &InteractionState{Status: InteractionStatusIncomplete, Incomplete: &IncompleteDetails{Reason: "max_output_tokens"}}
	})
	reducer := NewReducer()
	for _, event := range []Event{unknown(0), createdEvent(1), completed, unknown(3)} {
		if err := reducer.ApplyLenient(event); err != nil {
			t.Fatal(err)
		}
	}
	result, ok := reducer.LenientResult()
	if !ok || len(result.Output) != 0 || result.Incomplete == nil || result.Incomplete.Reason != "max_output_tokens" {
		t.Fatalf("result = %#v, ok = %t", result, ok)
	}
}

func TestLenientResultKeepsFailure(t *testing.T) {
	t.Parallel()

	reducer := NewReducer()
	failed := eventWith(1, EventInteractionFailed, func(event *Event) {
		event.State = &InteractionState{Status: InteractionStatusFailed}
		event.Error = &ProtocolError{Code: "provider_rate_limited", Message: "slow down", Retryable: true}
	})
	for _, event := range []Event{createdEvent(0), failed} {
		if err := reducer.ApplyLenient(event); err != nil {
			t.Fatal(err)
		}
	}
	result, ok := reducer.LenientResult()
	if !ok || result.Status != InteractionStatusFailed || result.Error == nil || result.Error.Code != "provider_rate_limited" {
		t.Fatalf("result = %#v, ok = %t", result, ok)
	}
}

func FuzzLenientStreamNeverPanics(f *testing.F) {
	for _, event := range textInteractionEvents("hello")[1:] {
		data, err := json.Marshal(event)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data, data)
	}
	f.Add([]byte(`{"sequence":1,"type":"output_item.added","item":{"id":"a","type":"message","message":{"content":[]}}}`),
		[]byte(`{"sequence":2,"type":"content_part.completed","item_id":"a","content_index":3,"part":{"type":"output_text","text":"x"}}`))
	f.Fuzz(func(_ *testing.T, first, second []byte) {
		reducer := NewReducer()
		_ = reducer.ApplyLenient(createdEvent(0))
		for _, data := range [][]byte{first, second} {
			if event, err := DecodeLenient[Event](data); err == nil {
				_ = reducer.ApplyLenient(event)
			}
		}
		_, _ = reducer.LenientResult()
		_, _ = DecodeLenient[InteractionResponse](first)
	})
}
