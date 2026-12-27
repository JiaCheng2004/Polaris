package v1

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReducerFoldsOrderedEventsIntoUnaryResponse(t *testing.T) {
	t.Parallel()

	events := textInteractionEvents("Hello")
	usage := UsageReport{Completeness: UsageCompletenessComplete, Records: []UsageRecord{{
		Dimension: UsageDimensionOutputTextTokens, Quantity: "1", Unit: UsageUnitToken,
		Billable: true, Source: UsageSourceProviderReported, Provider: "openai", Model: "openai/gpt-test",
	}}}
	events = insertBeforeTerminal(events,
		eventWith(len(events)-1, EventUsageFinal, func(event *Event) { event.Usage = &usage }),
		eventWith(len(events), EventContinuationUpdated, func(event *Event) {
			event.Continuation = &Continuation{Token: "sealed-token", Provider: "openai", ResolvedModel: "openai/gpt-test", RequiredFor: []string{"tool_loop"}}
		}),
	)
	resequence(events)

	response := reduce(t, events)
	if response.Status != InteractionStatusCompleted || len(response.Output) != 1 {
		t.Fatalf("response status/output = %s/%d", response.Status, len(response.Output))
	}
	if got := *response.Output[0].Message.Content[0].Text; got != "Hello" {
		t.Fatalf("output text = %q", got)
	}
	if response.Continuation == nil || response.Continuation.Token != "sealed-token" {
		t.Fatalf("continuation = %#v", response.Continuation)
	}
	if got := response.Usage.Records[0].Quantity; got != "1" {
		t.Fatalf("usage quantity = %q", got)
	}
}

// reduce folds the events and fails the test unless they form a valid response, which
// can also be encoded.
func reduce(t *testing.T, events []Event) *InteractionResponse {
	t.Helper()
	reducer := NewReducer()
	for _, event := range events {
		if err := reducer.Apply(event); err != nil {
			t.Fatalf("Apply(%s) error = %v", event.Type, err)
		}
	}
	response, err := reducer.Result()
	if err != nil {
		t.Fatalf("Result() error = %v", err)
	}
	if _, err := json.Marshal(response); err != nil {
		t.Fatalf("encode the response: %v", err)
	}
	return response
}

func TestReducerKeepsWhatWasUnfinishedAtTheEnd(t *testing.T) {
	t.Parallel()

	const complete = `{"city":"Los Angeles"}`
	stopped := map[EventType]func(*Event){
		EventInteractionIncomplete: func(event *Event) {
			event.State = &InteractionState{Status: InteractionStatusIncomplete, Incomplete: &IncompleteDetails{Reason: "max_output_tokens"}}
		},
		EventInteractionFailed: func(event *Event) {
			event.State = &InteractionState{Status: InteractionStatusFailed}
			event.Error = &ProtocolError{Code: "provider_timeout", Message: "The provider did not answer in time."}
		},
		EventInteractionCancelled: func(event *Event) { event.State = &InteractionState{Status: InteractionStatusCancelled} },
	}
	for kind, configure := range stopped {
		for arguments, want := range map[string]string{complete: complete, complete[:9]: "", "": ""} {
			// Without the event that completes the call.
			events := functionInteractionEvents(arguments, "", "{}")[:5]
			events = append(events, eventWith(5, kind, configure))
			call := reduce(t, events).Output[0]
			if call.Status != ItemStatusIncomplete || string(call.FunctionCall.Arguments) != want {
				t.Errorf("%s after arguments %q: item = %+v with arguments %q", kind, arguments, call, call.FunctionCall.Arguments)
			}
		}
		// A message whose first part had not begun has no content.
		events := slices.Concat(textInteractionEvents("")[:3], []Event{eventWith(3, kind, configure)})
		if message := reduce(t, events).Output[0]; message.Status != ItemStatusIncomplete || len(message.Message.Content) != 0 {
			t.Errorf("%s after an empty message: item = %+v", kind, message)
		}
	}
}

func TestReducerRefusesACompletedInteractionWithBrokenArguments(t *testing.T) {
	t.Parallel()

	events := functionInteractionEvents(`{"city":`, "", "{}")
	events = append(events[:5:5], eventWith(5, EventInteractionCompleted, func(event *Event) {
		event.State = &InteractionState{Status: InteractionStatusCompleted}
	}))
	reducer := NewReducer()
	for _, event := range events {
		if err := reducer.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reducer.Result(); !hasValidationCode(err, "invalid_json") && !hasValidationCode(err, "invalid_json_object") {
		t.Fatalf("Result() error = %v, want one about the arguments", err)
	}
}

func TestReducerRefusals(t *testing.T) {
	t.Parallel()

	const (
		message = `"item_id": "m", "output_index": 0, `
		call    = `"item_id": "f", "output_index": 1, `
		text    = `"item": {"id": "m", "type": "message", "message": {"role": "assistant", "content": [{"type": "output_text", "text": "x"}]}}`
		tool    = `"mcp_call": {"call_id": "c", "server_label": "s", "tool_name": "f", "arguments": {}}`
		usage   = `"usage": {"completeness": "complete"}`
	)
	event := func(sequence int, kind, payload string) Event {
		var event Event
		data := fmt.Sprintf(`{"protocol_version": "v1", "id": "e%d", "sequence": %[1]d, "type": %q, "timestamp": "2026-07-11T12:00:00Z", "interaction_id": "int_1", %s}`, sequence, kind, payload)
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatalf("%s: %v", data, err)
		}
		return event
	}
	const created = `"state": {"status": "created", "requested_model": "m", "resolved_provider": "openai", "resolved_model": "openai/m", "created_at": "2026-07-11T12:00:00Z"}`
	begun := []Event{
		event(0, "interaction.created", created),
		event(1, "output_item.added", message+`"item": {"id": "m", "type": "message", "status": "in_progress", "message": {"role": "assistant", "content": []}}`),
		event(2, "content_part.added", message+`"content_index": 0, "part": {"type": "output_text", "text": ""}`),
		event(3, "output_item.added", call+`"item": {"id": "f", "type": "function_call", "status": "in_progress", "function_call": {"call_id": "c1", "index": 0, "name": "f", "arguments": null}}`),
		event(4, "mcp.call.started", `"item_id": "c", "output_index": 2, "item": {"id": "c", "type": "mcp_call", "status": "in_progress", `+tool+`}`),
		event(5, "usage.final", usage),
	}
	start := func() *Reducer {
		reducer := NewReducer()
		for _, event := range begun {
			if err := reducer.Apply(event); err != nil {
				t.Fatal(err)
			}
		}
		return reducer
	}
	end := event(6, "interaction.cancelled", `"state": {"status": "cancelled"}`)
	finish := func(reducer *Reducer) string {
		if err := reducer.Apply(end); err != nil {
			t.Fatal(err)
		}
		response, err := reducer.Result()
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	undisturbed := finish(start())

	other := event(6, "interaction.in_progress", `"state": {"status": "in_progress"}`)
	other.InteractionID = "int_2"
	for want, event := range map[string]Event{
		"expected sequence 6":                      event(7, "interaction.in_progress", `"state": {"status": "in_progress"}`),
		"requires a string payload":                event(6, "text.delta", message+`"content_index": 0`),
		"interaction was already created":          event(6, "interaction.created", created),
		"interaction id changed from int_1":        other,
		"provider changed from openai to other":    event(6, "interaction.in_progress", `"provider": "other", "state": {"status": "in_progress"}`),
		"model changed from openai/m to other":     event(6, "interaction.in_progress", `"model": "other", "state": {"status": "in_progress"}`),
		"output index 4 would create a gap":        event(6, "output_item.added", `"item_id": "n", "output_index": 4, `+strings.Replace(text, `"m"`, `"n"`, 1)),
		"duplicate item id m":                      event(6, "output_item.added", `"item_id": "m", "output_index": 3, `+text),
		"unknown item id n":                        event(6, "output_item.completed", `"item_id": "n", "output_index": 0, `+strings.Replace(text, `"m"`, `"n"`, 1)),
		"item m is at output index 0, not 1":       event(6, "output_item.completed", `"item_id": "m", "output_index": 1, `+text),
		"changed type from message to mcp_call":    event(6, "output_item.completed", message+`"item": {"id": "m", "type": "mcp_call", `+tool+`}`),
		"item c is at output index 2, not 1":       event(6, "mcp.call.completed", `"item_id": "c", "output_index": 1, "item": {"id": "c", "type": "mcp_call", `+tool+`}`),
		"item m changed type":                      event(6, "mcp.call.completed", message+`"item": {"id": "m", "type": "mcp_call", `+tool+`}`),
		"content index 2 would create a gap":       event(6, "content_part.added", message+`"content_index": 2, "part": {"type": "output_text", "text": ""}`),
		"item f is not a message":                  event(6, "content_part.added", call+`"content_index": 0, "part": {"type": "output_text", "text": ""}`),
		"content_part.added): unknown item id n":   event(6, "content_part.added", `"item_id": "n", "output_index": 0, "content_index": 1, "part": {"type": "output_text", "text": ""}`),
		"(content_part.added): item m is at":       event(6, "content_part.added", `"item_id": "m", "output_index": 1, "content_index": 1, "part": {"type": "output_text", "text": ""}`),
		"completed): unknown content index 1":      event(6, "content_part.completed", message+`"content_index": 1, "part": {"type": "output_text", "text": "x"}`),
		"(content_part.completed): item f is not":  event(6, "content_part.completed", call+`"content_index": 0, "part": {"type": "output_text", "text": "x"}`),
		"content part 0 changed type":              event(6, "content_part.completed", message+`"content_index": 0, "part": {"type": "refusal", "text": "x"}`),
		"(text.delta): unknown content index 1":    event(6, "text.delta", message+`"content_index": 1, "delta": "x"`),
		"(text.delta): item f is not a message":    event(6, "text.delta", call+`"content_index": 0, "delta": "x"`),
		"is output_text, expected refusal":         event(6, "refusal.delta", message+`"content_index": 0, "delta": "x"`),
		"output_text, expected reasoning_summary":  event(6, "reasoning_summary.delta", message+`"content_index": 0, "delta": "x"`),
		"item m is not a function call":            event(6, "function_arguments.delta", message+`"tool_call_index": 0, "delta": "x"`),
		"item f is at output index 1, not 2":       event(6, "function_arguments.delta", `"item_id": "f", "output_index": 2, "tool_call_index": 0, "delta": "x"`),
		"function call index is 0, not 1":          event(6, "function_arguments.delta", call+`"tool_call_index": 1, "delta": "x"`),
		"(function_arguments.delta): unknown item": event(6, "function_arguments.delta", `"item_id": "n", "output_index": 1, "tool_call_index": 0, "delta": "x"`),
		"content part 0 is not output audio":       event(6, "audio.delta", message+`"content_index": 0, "blob_delta": {"sequence": 0, "data": "aA=="}`),
		"content part 1 is not output audio":       event(6, "audio.delta", message+`"content_index": 1, "blob_delta": {"sequence": 0, "data": "aA=="}`),
		"(audio.delta): item f is not a message":   event(6, "audio.delta", call+`"content_index": 0, "blob_delta": {"sequence": 0, "data": "aA=="}`),
		"usage delta follows final usage":          event(6, "usage.delta", usage),
		"usage final was already received":         event(6, "usage.final", usage),
	} {
		reducer := start()
		if err := reducer.Apply(event); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want %q", event.Type, err, want)
			continue
		}
		if got := finish(reducer); got != undisturbed {
			t.Errorf("%s was refused, but has changed the response:\n%s\nwant\n%s", event.Type, got, undisturbed)
		}
	}

	reducer := NewReducer()
	if err := reducer.Apply(event(0, "warning", `"warning": {"code": "x", "message": "m"}`)); err == nil || !strings.Contains(err.Error(), "first event must be interaction.created") {
		t.Errorf("a stream that begins with a warning: %v", err)
	}
	if _, err := reducer.Result(); err == nil || !strings.Contains(err.Error(), "missing created event") {
		t.Errorf("Result() of nothing: %v", err)
	}
	reducer = start()
	finish(reducer)
	if err := reducer.Apply(event(7, "warning", `"warning": {"code": "x", "message": "m"}`)); err == nil || !strings.Contains(err.Error(), "follows terminal state") {
		t.Errorf("an event after the last one: %v", err)
	}
}

func TestStatusesOnlyGoForward(t *testing.T) {
	t.Parallel()

	const final = "requires_action completed incomplete failed cancelled"
	for from, want := range map[InteractionStatus]string{
		InteractionStatusCreated:        "queued in_progress " + final,
		InteractionStatusQueued:         "in_progress " + final,
		InteractionStatusInProgress:     final,
		InteractionStatusRequiresAction: "",
		InteractionStatusCompleted:      "",
		InteractionStatusIncomplete:     "",
		InteractionStatusFailed:         "",
		InteractionStatusCancelled:      "",
	} {
		var next []string
		for _, to := range strings.Fields("created queued in_progress " + final) {
			if validTransition(from, InteractionStatus(to)) {
				next = append(next, to)
			}
		}
		if got := strings.Join(next, " "); got != want {
			t.Errorf("after %s come %q, want %q", from, got, want)
		}
		if from.Terminal() != (want == "") {
			t.Errorf("%s: Terminal() = %v", from, from.Terminal())
		}
	}
}

func TestReducerRequiresTerminalEvent(t *testing.T) {
	t.Parallel()

	reducer := NewReducer()
	if err := reducer.Apply(createdEvent(0)); err != nil {
		t.Fatal(err)
	}
	if _, err := reducer.Result(); err == nil || !strings.Contains(err.Error(), "missing terminal") {
		t.Fatalf("Result() error = %v", err)
	}
}

func TestFunctionArgumentFragmentsFoldAtEveryBoundary(t *testing.T) {
	t.Parallel()

	arguments := `{"city":"Los Angeles","days":2}`
	for split := 0; split <= len(arguments); split++ {
		reducer := NewReducer()
		events := functionInteractionEvents(arguments[:split], arguments[split:], arguments)
		for _, event := range events {
			if err := reducer.Apply(event); err != nil {
				t.Fatalf("split %d Apply(%s) error = %v", split, event.Type, err)
			}
		}
		response, err := reducer.Result()
		if err != nil {
			t.Fatalf("split %d Result() error = %v", split, err)
		}
		if got := string(response.Output[0].FunctionCall.Arguments); got != arguments {
			t.Fatalf("split %d arguments = %q", split, got)
		}
	}
}

func TestTextFragmentsFoldAcrossPartitions(t *testing.T) {
	t.Parallel()

	text := "reasoned answer with unicode: 世界"
	for first := 0; first <= len(text); first++ {
		for second := first; second <= len(text); second++ {
			events := textInteractionEventsFromFragments(text[:first], text[first:second], text[second:])
			reducer := NewReducer()
			for _, event := range events {
				if err := reducer.Apply(event); err != nil {
					t.Fatalf("partition %d/%d Apply(%s) error = %v", first, second, event.Type, err)
				}
			}
			response, err := reducer.Result()
			if err != nil {
				t.Fatalf("partition %d/%d Result() error = %v", first, second, err)
			}
			if got := *response.Output[0].Message.Content[0].Text; got != text {
				t.Fatalf("partition %d/%d text = %q", first, second, got)
			}
		}
	}
}

func createdEvent(sequence int) Event {
	return eventWith(sequence, EventInteractionCreated, func(event *Event) {
		event.State = &InteractionState{
			Status: InteractionStatusCreated, RequestedModel: "openai/gpt-test",
			ResolvedProvider: "openai", ResolvedModel: "openai/gpt-test", CreatedAt: testEventTime(),
		}
	})
}

func textInteractionEvents(text string) []Event {
	return textInteractionEventsFromFragments(text)
}

func textInteractionEventsFromFragments(fragments ...string) []Event {
	empty := ""
	events := []Event{
		createdEvent(0),
		eventWith(1, EventInteractionInProgress, func(event *Event) {
			event.State = &InteractionState{Status: InteractionStatusInProgress}
		}),
		eventWith(2, EventOutputItemAdded, func(event *Event) {
			event.ItemID = "item_1"
			event.Item = &Item{ID: "item_1", Type: ItemTypeMessage, Status: ItemStatusInProgress, Message: &Message{Role: RoleAssistant, Content: []ContentPart{}}}
		}),
		eventWith(3, EventContentPartAdded, func(event *Event) {
			event.ItemID = "item_1"
			event.Part = &ContentPart{Type: ContentTypeOutputText, Text: &empty}
		}),
	}
	sequence := 4
	fullText := ""
	for _, fragment := range fragments {
		fullText += fragment
		events = append(events, eventWith(sequence, EventTextDelta, func(event *Event) {
			event.ItemID = "item_1"
			event.Delta = &fragment
		}))
		sequence++
	}
	completedText := fullText
	events = append(events,
		eventWith(sequence, EventContentPartCompleted, func(event *Event) {
			event.ItemID = "item_1"
			event.Part = &ContentPart{Type: ContentTypeOutputText, Text: &completedText}
		}),
		eventWith(sequence+1, EventOutputItemCompleted, func(event *Event) {
			event.ItemID = "item_1"
			event.Item = &Item{
				ID: "item_1", Type: ItemTypeMessage, Status: ItemStatusCompleted,
				Message: &Message{Role: RoleAssistant, Content: []ContentPart{{Type: ContentTypeOutputText, Text: &completedText}}},
			}
		}),
		eventWith(sequence+2, EventInteractionCompleted, func(event *Event) {
			event.State = &InteractionState{Status: InteractionStatusCompleted}
		}),
	)
	return events
}

func functionInteractionEvents(first, second, full string) []Event {
	firstDelta, secondDelta := first, second
	events := []Event{
		createdEvent(0),
		eventWith(1, EventInteractionInProgress, func(event *Event) { event.State = &InteractionState{Status: InteractionStatusInProgress} }),
		eventWith(2, EventOutputItemAdded, func(event *Event) {
			event.ItemID = "call_item"
			event.Item = &Item{ID: "call_item", Type: ItemTypeFunctionCall, Status: ItemStatusInProgress, FunctionCall: &FunctionCall{CallID: "call_1", Index: 0, Name: "weather"}}
		}),
		eventWith(3, EventFunctionArgumentsDelta, func(event *Event) {
			event.ItemID = "call_item"
			event.Delta = &firstDelta
		}),
		eventWith(4, EventFunctionArgumentsDelta, func(event *Event) {
			event.ItemID = "call_item"
			event.Delta = &secondDelta
		}),
		eventWith(5, EventOutputItemCompleted, func(event *Event) {
			event.ItemID = "call_item"
			event.Item = &Item{ID: "call_item", Type: ItemTypeFunctionCall, Status: ItemStatusCompleted, FunctionCall: &FunctionCall{CallID: "call_1", Index: 0, Name: "weather", Arguments: json.RawMessage(full)}}
		}),
		eventWith(6, EventInteractionCompleted, func(event *Event) { event.State = &InteractionState{Status: InteractionStatusCompleted} }),
	}
	return events
}

func eventWith(sequence int, kind EventType, configure func(*Event)) Event {
	event := Event{
		ProtocolVersion: Version,
		ID:              "evt_" + string(rune('a'+sequence)),
		Sequence:        uint64(sequence),
		Type:            kind,
		Timestamp:       testEventTime().Add(time.Duration(sequence) * time.Millisecond),
		InteractionID:   "int_1",
		Provider:        "openai",
		Model:           "openai/gpt-test",
	}
	configure(&event)
	return event
}

func insertBeforeTerminal(events []Event, inserted ...Event) []Event {
	result := append([]Event(nil), events[:len(events)-1]...)
	result = append(result, inserted...)
	result = append(result, events[len(events)-1])
	return result
}

func resequence(events []Event) {
	for index := range events {
		events[index].Sequence = uint64(index)
		events[index].ID = "evt_" + string(rune('a'+index))
	}
}

func testEventTime() time.Time {
	return time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
}
