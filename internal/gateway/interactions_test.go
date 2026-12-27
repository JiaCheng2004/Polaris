package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

func TestCanonicalInteractionsUnaryAndStrictFailure(t *testing.T) {
	upstream := httptest.NewServer(goldenOpenAIMock(t))
	defer upstream.Close()
	engine := newGateway(t, Dependencies{Config: goldenConfig(upstream.URL+"/v1", "http://unused.invalid")})

	body := canonicalInteractionBody(t)
	request := httptest.NewRequest(http.MethodPost, "/v1/interactions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
	var interaction protocolv1.InteractionResponse
	if err := json.Unmarshal(response.Body.Bytes(), &interaction); err != nil {
		t.Fatalf("decode interaction response: %v", err)
	}
	if err := interaction.Validate(); err != nil {
		t.Fatalf("interaction.Validate() error = %v", err)
	}
	if interaction.Status != protocolv1.InteractionStatusCompleted || interaction.ResolvedProvider != "openai" || interaction.ResolvedModel != "openai/gpt-6.2-sol" {
		t.Fatalf("interaction identity/status = %#v", interaction)
	}
	if len(interaction.Output) != 1 || interaction.Output[0].Message == nil || *interaction.Output[0].Message.Content[0].Text != "pong" {
		t.Fatalf("interaction output = %#v", interaction.Output)
	}

	invalid := strings.TrimSuffix(body, "}") + `,"unknown_field":true}`
	request = httptest.NewRequest(http.MethodPost, "/v1/interactions", strings.NewReader(invalid))
	request.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_json","param":"unknown_field"`) {
		t.Fatalf("strict decode status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestCanonicalInteractionsStreamIsTypedAndReducible(t *testing.T) {
	upstream := httptest.NewServer(goldenOpenAIMock(t))
	defer upstream.Close()
	engine := newGateway(t, Dependencies{Config: goldenConfig(upstream.URL+"/v1", "http://unused.invalid")})

	request := httptest.NewRequest(http.MethodPost, "/v1/interactions", strings.NewReader(canonicalInteractionBody(t)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "[DONE]") {
		t.Fatalf("canonical stream used legacy sentinel: %s", response.Body.String())
	}

	reducer := protocolv1.NewReducer()
	events := gatewayInteractionEvents(t, response.Body.String())
	if len(events) < 7 {
		t.Fatalf("event count = %d stream=%s", len(events), response.Body.String())
	}
	for _, event := range events {
		if err := reducer.Apply(event); err != nil {
			t.Fatalf("Apply(%s) error = %v", event.Type, err)
		}
	}
	interaction, err := reducer.Result()
	if err != nil {
		t.Fatalf("Result() error = %v", err)
	}
	if interaction.Status != protocolv1.InteractionStatusCompleted || len(interaction.Output) != 1 || *interaction.Output[0].Message.Content[0].Text != "pong" {
		t.Fatalf("reduced interaction = %#v", interaction)
	}
	if events[len(events)-1].Type != protocolv1.EventInteractionCompleted {
		t.Fatalf("terminal event = %s", events[len(events)-1].Type)
	}
}

func canonicalInteractionBody(t *testing.T) string {
	t.Helper()
	text := "ping"
	request := protocolv1.InteractionRequest{
		ProtocolVersion: protocolv1.Version,
		Model:           "openai/gpt-6.2-sol",
		Input: []protocolv1.Item{{
			ID: "input_1", Type: protocolv1.ItemTypeMessage,
			Message: &protocolv1.Message{Role: protocolv1.RoleUser, Content: []protocolv1.ContentPart{{Type: protocolv1.ContentTypeInputText, Text: &text}}},
		}},
		Output: protocolv1.OutputSpec{
			Modalities: []protocolv1.OutputModality{protocolv1.OutputModalityText},
			Text:       &protocolv1.TextOutputSpec{Format: protocolv1.TextFormatText},
		},
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return string(payload)
}

func gatewayInteractionEvents(t *testing.T, stream string) []protocolv1.Event {
	t.Helper()
	var events []protocolv1.Event
	for frame := range strings.SplitSeq(stream, "\n\n") {
		for line := range strings.SplitSeq(frame, "\n") {
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var event protocolv1.Event
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
				t.Fatalf("decode canonical event: %v", err)
			}
			events = append(events, event)
		}
	}
	return events
}
