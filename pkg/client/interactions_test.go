package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

func TestCreateInteractionValidatesCanonicalResponse(t *testing.T) {
	t.Parallel()
	createdAt := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/interactions" || request.Header.Get("Accept") != "application/json" {
			t.Fatalf("request = %s %s accept=%q", request.Method, request.URL.Path, request.Header.Get("Accept"))
		}
		writer.Header().Set("Content-Type", "application/json")
		response := interactionSDKResponse(createdAt)
		_ = json.NewEncoder(writer).Encode(response)
	}))
	defer server.Close()
	client, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	response, err := client.CreateInteraction(context.Background(), interactionSDKRequest())
	if err != nil {
		t.Fatalf("CreateInteraction() error = %v", err)
	}
	if response.Status != InteractionStatusCompleted || len(response.Output) != 1 || *response.Output[0].Message.Content[0].Text != "hello" {
		t.Fatalf("response = %#v", response)
	}
}

func TestStreamInteractionValidatesOrderingAndReduces(t *testing.T) {
	t.Parallel()
	createdAt := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Accept") != "text/event-stream" {
			t.Fatalf("Accept = %q", request.Header.Get("Accept"))
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		for _, event := range interactionSDKEvents(createdAt) {
			payload, _ := json.Marshal(event)
			_, _ = fmt.Fprintf(writer, "event: %s\ndata: %s\n\n", event.Type, payload)
		}
	}))
	defer server.Close()
	client, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	stream, err := client.StreamInteraction(context.Background(), interactionSDKRequest())
	if err != nil {
		t.Fatalf("StreamInteraction() error = %v", err)
	}
	defer func() { _ = stream.Close() }()
	count := 0
	for stream.Next() {
		count++
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream.Err() = %v", err)
	}
	if count != len(interactionSDKEvents(createdAt)) {
		t.Fatalf("event count = %d", count)
	}
	result, ok := stream.Result()
	if !ok || result.Status != InteractionStatusCompleted || *result.Output[0].Message.Content[0].Text != "hello" {
		t.Fatalf("result = %#v, ok=%t", result, ok)
	}
}

func TestInteractionProjectionErrorExposesDetails(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = writer.Write([]byte(`{"error":{"message":"cannot project","type":"invalid_request_error","code":"interaction_projection_not_supported","details":{"translation_plan":{"rejected":[{"code":"developer_role_unavailable"}]}}}}`))
	}))
	defer server.Close()
	client, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	_, err = client.CreateInteraction(context.Background(), interactionSDKRequest())
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(apiErr.Details), "developer_role_unavailable") {
		t.Fatalf("error = %#v", err)
	}
}

// sdkEventWire returns the events as a stream. extend may change the members of
// each event.
func sdkEventWire(t *testing.T, extend func(map[string]any)) string {
	t.Helper()
	var wire strings.Builder
	for _, event := range interactionSDKEvents(time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)) {
		payload, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		var members map[string]any
		if err := json.Unmarshal(payload, &members); err != nil {
			t.Fatal(err)
		}
		extend(members)
		if payload, err = json.Marshal(members); err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(&wire, "event: %s\ndata: %s\n\n", event.Type, payload)
	}
	return wire.String()
}

func TestInteractionStreamToleratesNewerGateway(t *testing.T) {
	t.Parallel()
	wire := sdkEventWire(t, func(event map[string]any) {
		event["sequence"] = event["sequence"].(float64) + 1
		event["future"] = map[string]any{"a": 1}
		if item, ok := event["item"].(map[string]any); ok {
			item["future"] = true
		}
	})
	wire = "event: stream.opened\ndata: {\"type\":\"stream.opened\",\"sequence\":0,\"region\":\"eu\"}\n\n" + wire
	for _, ending := range []string{"", "data: [DONE]\n\n"} {
		stream := newInteractionStream(testEventStream(strings.NewReader(wire + ending)))
		var kinds []string
		for stream.Next() {
			kinds = append(kinds, string(stream.Event().Type))
			if _, ok := stream.Result(); ok != (stream.Event().Type == InteractionEventCompleted) {
				t.Errorf("Result() = %t after %s", ok, stream.Event().Type)
			}
		}
		if stream.Err() != nil || len(kinds) != 9 || kinds[0] != "stream.opened" {
			t.Fatalf("events = %v, error = %v", kinds, stream.Err())
		}
		result, ok := stream.Result()
		if !ok || *result.Output[0].Message.Content[0].Text != "hello" {
			t.Fatalf("result = %#v, %t", result, ok)
		}
	}
}

func TestInteractionStreamReportsFailures(t *testing.T) {
	t.Parallel()
	wire := sdkEventWire(t, func(map[string]any) {})
	created := wire[:strings.Index(wire, "\n\n")+2]
	for name, test := range map[string]struct {
		wire  string
		check func(error) bool
	}{
		"no terminal event": {created, func(err error) bool { return errors.Is(err, io.ErrUnexpectedEOF) }},
		"early marker":      {created + "data: [DONE]\n\n", func(err error) bool { return errors.Is(err, io.ErrUnexpectedEOF) }},
		"repeated event":    {created + created, func(err error) bool { return strings.Contains(err.Error(), "sequence") }},
		"no payload": {created + `data: {"sequence":1,"type":"text.delta"}` + "\n\n", func(err error) bool {
			return strings.Contains(err.Error(), "requires delta")
		}},
		"gateway error": {created + `data: {"error":{"type":"timeout_error","code":"provider_timeout","message":"too slow"}}` + "\n\n", func(err error) bool {
			var apiErr *APIError
			return errors.As(err, &apiErr) && apiErr.StatusCode == 504 && apiErr.Code == "provider_timeout" && apiErr.RequestID == testRequestID
		}},
	} {
		stream := newInteractionStream(testEventStream(strings.NewReader(test.wire)))
		if !stream.Next() || stream.Next() || stream.Err() == nil || !test.check(stream.Err()) {
			t.Errorf("%s: error = %v", name, stream.Err())
		}
		if _, ok := stream.Result(); ok {
			t.Errorf("%s: the stream has a result", name)
		}
	}
}

func TestFailedInteractionIsDataOfTheStream(t *testing.T) {
	t.Parallel()
	wire := sdkEventWire(t, func(map[string]any) {})
	created := wire[:strings.Index(wire, "\n\n")+2]
	failed := `data: {"sequence":1,"type":"interaction.failed","interaction_id":"int_test","state":{"status":"failed"},"error":{"code":"provider_rate_limited","message":"slow down","retryable":true}}` + "\n\n"
	stream := newInteractionStream(testEventStream(strings.NewReader(created + failed)))
	events := 0
	for stream.Next() {
		events++
	}
	if events != 2 || stream.Err() != nil {
		t.Fatalf("events = %d, error = %v", events, stream.Err())
	}
	if result, ok := stream.Result(); !ok || result.Error == nil || result.Error.Code != "provider_rate_limited" {
		t.Fatalf("result = %#v, %t", result, ok)
	}
}

func TestCreateInteractionToleratesNewerGateway(t *testing.T) {
	t.Parallel()
	bodies := map[string]bool{
		`{"id":"int_1","status":"paused","future":1,"output":[{"id":"a","type":"browser","browser":{}}],"usage":{"future":1}}`: true,
		`{"id":"int_1","status":"completed","output":[{"id":"a","type":"message"}]}`:                                           false,
		`{}`: false,
	}
	for body, accepted := range bodies {
		server := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		})
		response, err := newTestClient(t, server.URL).CreateInteraction(context.Background(), interactionSDKRequest())
		if accepted != (err == nil) || accepted && response.Output[0].Type != "browser" {
			t.Errorf("%s: response = %#v, error = %v", body, response, err)
		}
	}
}

func TestInteractionRequestsStayStrict(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, "http://127.0.0.1:1")
	invalid := interactionSDKRequest()
	invalid.Input[0].Type = "browser"
	for _, request := range []*InteractionRequest{nil, {}, invalid} {
		var requestErr *RequestError
		if _, err := client.CreateInteraction(context.Background(), request); err == nil || errors.As(err, &requestErr) {
			t.Errorf("CreateInteraction(%v) error = %v", request, err)
		}
		if _, err := client.StreamInteraction(context.Background(), request); err == nil || errors.As(err, &requestErr) {
			t.Errorf("StreamInteraction(%v) error = %v", request, err)
		}
	}
}

func interactionSDKRequest() *InteractionRequest {
	text := "hello"
	return &InteractionRequest{
		ProtocolVersion: CanonicalProtocolVersion,
		Model:           "openai/gpt-test",
		Input: []protocolv1.Item{{
			ID: "input_1", Type: protocolv1.ItemTypeMessage,
			Message: &protocolv1.Message{Role: protocolv1.RoleUser, Content: []protocolv1.ContentPart{{Type: protocolv1.ContentTypeInputText, Text: &text}}},
		}},
		Output: protocolv1.OutputSpec{Modalities: []protocolv1.OutputModality{protocolv1.OutputModalityText}, Text: &protocolv1.TextOutputSpec{Format: protocolv1.TextFormatText}},
	}
}

func interactionSDKResponse(createdAt time.Time) protocolv1.InteractionResponse {
	text := "hello"
	return protocolv1.InteractionResponse{
		ProtocolVersion:  protocolv1.Version,
		ID:               "int_test",
		Status:           protocolv1.InteractionStatusCompleted,
		CreatedAt:        createdAt,
		RequestedModel:   "openai/gpt-test",
		ResolvedProvider: "openai",
		ResolvedModel:    "openai/gpt-test",
		Output: []protocolv1.Item{{
			ID: "item_1", Type: protocolv1.ItemTypeMessage, Status: protocolv1.ItemStatusCompleted,
			Message: &protocolv1.Message{Role: protocolv1.RoleAssistant, Content: []protocolv1.ContentPart{{Type: protocolv1.ContentTypeOutputText, Text: &text}}},
		}},
		Usage: protocolv1.UsageReport{Completeness: protocolv1.UsageCompletenessComplete},
	}
}

func interactionSDKEvents(createdAt time.Time) []protocolv1.Event {
	empty, hello := "", "hello"
	base := func(sequence uint64, kind protocolv1.EventType) protocolv1.Event {
		return protocolv1.Event{
			ProtocolVersion: protocolv1.Version,
			ID:              fmt.Sprintf("evt_%d", sequence), Sequence: sequence, Type: kind,
			Timestamp:     createdAt.Add(time.Duration(sequence) * time.Millisecond),
			InteractionID: "int_test", Provider: "openai", Model: "openai/gpt-test",
		}
	}
	events := make([]protocolv1.Event, 8)
	events[0] = base(0, protocolv1.EventInteractionCreated)
	events[0].State = &protocolv1.InteractionState{Status: protocolv1.InteractionStatusCreated, RequestedModel: "openai/gpt-test", ResolvedProvider: "openai", ResolvedModel: "openai/gpt-test", CreatedAt: createdAt}
	events[1] = base(1, protocolv1.EventInteractionInProgress)
	events[1].State = &protocolv1.InteractionState{Status: protocolv1.InteractionStatusInProgress}
	events[2] = base(2, protocolv1.EventOutputItemAdded)
	events[2].ItemID, events[2].Item = "item_1", &protocolv1.Item{ID: "item_1", Type: protocolv1.ItemTypeMessage, Status: protocolv1.ItemStatusInProgress, Message: &protocolv1.Message{Role: protocolv1.RoleAssistant}}
	events[3] = base(3, protocolv1.EventContentPartAdded)
	events[3].ItemID, events[3].Part = "item_1", &protocolv1.ContentPart{Type: protocolv1.ContentTypeOutputText, Text: &empty}
	events[4] = base(4, protocolv1.EventTextDelta)
	events[4].ItemID, events[4].Delta = "item_1", &hello
	events[5] = base(5, protocolv1.EventContentPartCompleted)
	events[5].ItemID, events[5].Part = "item_1", &protocolv1.ContentPart{Type: protocolv1.ContentTypeOutputText, Text: &hello}
	events[6] = base(6, protocolv1.EventOutputItemCompleted)
	events[6].ItemID, events[6].Item = "item_1", &protocolv1.Item{ID: "item_1", Type: protocolv1.ItemTypeMessage, Status: protocolv1.ItemStatusCompleted, Message: &protocolv1.Message{Role: protocolv1.RoleAssistant, Content: []protocolv1.ContentPart{{Type: protocolv1.ContentTypeOutputText, Text: &hello}}}}
	events[7] = base(7, protocolv1.EventInteractionCompleted)
	events[7].State = &protocolv1.InteractionState{Status: protocolv1.InteractionStatusCompleted}
	return events
}
