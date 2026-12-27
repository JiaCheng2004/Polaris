package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// parallelToolStream is the shape OpenAI-compatible providers emit for two
// parallel calls: only the first fragment of a call carries its id and name,
// every later fragment is correlated by index alone, and fragments of different
// calls may interleave.
var parallelToolStream = []string{
	`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1744329600,"model":"grok-4.7","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`,
	`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1744329600,"model":"grok-4.7","choices":[{"index":0,"delta":{"content":"Checking"},"finish_reason":null}]}`,
	`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1744329600,"model":"grok-4.7","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"lookup","arguments":""}}]},"finish_reason":null}]}`,
	`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1744329600,"model":"grok-4.7","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]},"finish_reason":null}]}`,
	`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1744329600,"model":"grok-4.7","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"lookup","arguments":""}}]},"finish_reason":null}]}`,
	`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1744329600,"model":"grok-4.7","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"{\"city\":"}},{"index":0,"function":{"arguments":"\"SF\"}"}}]},"finish_reason":null}]}`,
	`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1744329600,"model":"grok-4.7","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"\"LA\"}"}}]},"finish_reason":null}]}`,
	`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1744329600,"model":"grok-4.7","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1744329600,"model":"grok-4.7","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`,
}

const (
	wantCallArgumentsA = `{"city":"SF"}`
	wantCallArgumentsB = `{"city":"LA"}`
)

type wireEvent struct {
	name string
	data map[string]any
	raw  string
}

func (e wireEvent) kind() string {
	value, _ := e.data["type"].(string)
	return value
}

// index returns a required integer member. A zero index is as significant as
// any other, so an omitted member is a wire defect rather than a default.
func (e wireEvent) index(t *testing.T, key string) int {
	t.Helper()
	value, ok := e.data[key].(float64)
	if !ok {
		t.Fatalf("%s event has no %q member: %s", e.kind(), key, e.raw)
	}
	return int(value)
}

func (e wireEvent) object(t *testing.T, key string) map[string]any {
	t.Helper()
	value, ok := e.data[key].(map[string]any)
	if !ok {
		t.Fatalf("%s event has no %q object: %s", e.kind(), key, e.raw)
	}
	return value
}

func parseWireEvents(t *testing.T, body string) []wireEvent {
	t.Helper()
	var events []wireEvent
	for frame := range strings.SplitSeq(strings.TrimSpace(body), "\n\n") {
		var event wireEvent
		for line := range strings.SplitSeq(frame, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				event.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				event.raw = strings.TrimPrefix(line, "data: ")
			}
		}
		if event.raw == "" {
			continue
		}
		if event.raw == "[DONE]" {
			event.name = "[DONE]"
			events = append(events, event)
			continue
		}
		if err := json.Unmarshal([]byte(event.raw), &event.data); err != nil {
			t.Fatalf("decode stream event %q: %v", event.raw, err)
		}
		events = append(events, event)
	}
	return events
}

func streamConversation(t *testing.T, path, body string, frames []string) string {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, frame := range frames {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)

	cfg := testConfig(t)
	cfg.Providers = map[string]config.ProviderConfig{
		"xai": {
			APIKey:  "sk-xai",
			BaseURL: upstream.URL,
			Timeout: 5 * time.Second,
			Models: map[string]config.ModelConfig{
				"grok-4.7": {
					Modality: modality.ModalityChat,
					Capabilities: []modality.Capability{
						modality.CapabilityStreaming,
						modality.CapabilityFunctionCalling,
					},
				},
			},
		},
	}
	cfg.Routing.Aliases = map[string]string{"default-chat": "xai/grok-4.7"}

	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if path == "/v1/interactions" {
		request.Header.Set("Accept", "text/event-stream")
	}
	response := httptest.NewRecorder()
	newGateway(t, Dependencies{Config: cfg}).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("%s status = %d body=%s", path, response.Code, response.Body.String())
	}
	return response.Body.String()
}

func TestMessagesStreamFollowsAnthropicEventProtocol(t *testing.T) {
	body := streamConversation(t, "/v1/messages", `{
		"model":"default-chat","max_tokens":128,"stream":true,
		"messages":[{"role":"user","content":"Weather in SF and LA?"}],
		"tools":[{"name":"lookup","input_schema":{"type":"object"}}]
	}`, parallelToolStream)

	type block struct {
		kind, id, name, content string
		stopped                 bool
	}
	var blocks []*block
	open := -1
	var stopReason string
	var outputTokens float64
	events := parseWireEvents(t, body)
	for position, event := range events {
		if event.name == "[DONE]" {
			t.Fatal("the Messages protocol ends with message_stop and has no [DONE] marker")
		}
		if event.name != event.kind() {
			t.Fatalf("event name %q does not match payload type %q", event.name, event.kind())
		}
		switch event.kind() {
		case "message_start":
			if position != 0 {
				t.Fatalf("message_start arrived at position %d", position)
			}
		case "content_block_start":
			index := event.index(t, "index")
			if open != -1 {
				t.Fatalf("block %d started while block %d was still open", index, open)
			}
			if index != len(blocks) {
				t.Fatalf("block index %d is out of order, want %d", index, len(blocks))
			}
			content := event.object(t, "content_block")
			started := &block{kind: content["type"].(string)}
			started.id, _ = content["id"].(string)
			started.name, _ = content["name"].(string)
			blocks = append(blocks, started)
			open = index
		case "content_block_delta":
			index := event.index(t, "index")
			if index != open {
				t.Fatalf("delta for block %d while block %d is open", index, open)
			}
			delta := event.object(t, "delta")
			for _, member := range []string{"text", "partial_json"} {
				if value, ok := delta[member].(string); ok {
					blocks[index].content += value
				}
			}
		case "content_block_stop":
			index := event.index(t, "index")
			if index != open {
				t.Fatalf("stop for block %d while block %d is open", index, open)
			}
			blocks[index].stopped = true
			open = -1
		case "message_delta":
			stopReason, _ = event.object(t, "delta")["stop_reason"].(string)
			outputTokens, _ = event.object(t, "usage")["output_tokens"].(float64)
		case "message_stop":
			if position != len(events)-1 {
				t.Fatal("message_stop was not the last event")
			}
		}
	}

	want := []block{
		{kind: "text", content: "Checking", stopped: true},
		{kind: "tool_use", id: "call_a", name: "lookup", content: wantCallArgumentsA, stopped: true},
		{kind: "tool_use", id: "call_b", name: "lookup", content: wantCallArgumentsB, stopped: true},
	}
	if len(blocks) != len(want) {
		t.Fatalf("got %d content blocks, want %d: %s", len(blocks), len(want), body)
	}
	for index := range want {
		if *blocks[index] != want[index] {
			t.Errorf("block %d = %+v, want %+v", index, *blocks[index], want[index])
		}
	}
	if stopReason != "tool_use" {
		t.Errorf("stop_reason = %q, want tool_use", stopReason)
	}
	if outputTokens != 7 {
		t.Errorf("message_delta output_tokens = %v, want 7", outputTokens)
	}
}

func TestResponsesStreamFollowsOpenAIEventProtocol(t *testing.T) {
	body := streamConversation(t, "/v1/responses", `{
		"model":"default-chat","stream":true,
		"input":[{"role":"user","content":"Weather in SF and LA?"}],
		"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]
	}`, parallelToolStream)

	type call struct{ id, name, streamed, done string }
	calls := map[int]*call{}
	var text string
	events := parseWireEvents(t, body)
	for position, event := range events {
		if event.name == "[DONE]" {
			t.Fatal("the Responses protocol ends with a terminal response event and has no [DONE] marker")
		}
		if event.name != event.kind() {
			t.Fatalf("event name %q does not match payload type %q", event.name, event.kind())
		}
		if got := event.index(t, "sequence_number"); got != position {
			t.Fatalf("sequence_number = %d at position %d", got, position)
		}
		switch event.kind() {
		case "response.output_item.added":
			index := event.index(t, "output_index")
			item := event.object(t, "item")
			if item["type"] != "function_call" {
				continue
			}
			if calls[index] != nil {
				t.Fatalf("output item %d was added twice", index)
			}
			calls[index] = &call{id: item["call_id"].(string), name: item["name"].(string)}
		case "response.output_text.delta":
			event.index(t, "output_index")
			event.index(t, "content_index")
			text += event.data["delta"].(string)
		case "response.function_call_arguments.delta":
			calls[event.index(t, "output_index")].streamed += event.data["delta"].(string)
		case "response.output_item.done":
			item := event.object(t, "item")
			if item["type"] == "function_call" {
				calls[event.index(t, "output_index")].done, _ = item["arguments"].(string)
			}
		}
	}

	if text != "Checking" {
		t.Errorf("streamed text = %q, want Checking", text)
	}
	want := map[int]call{
		1: {id: "call_a", name: "lookup", streamed: wantCallArgumentsA, done: wantCallArgumentsA},
		2: {id: "call_b", name: "lookup", streamed: wantCallArgumentsB, done: wantCallArgumentsB},
	}
	if len(calls) != len(want) {
		t.Fatalf("got %d function calls, want %d: %s", len(calls), len(want), body)
	}
	for index, expected := range want {
		if calls[index] == nil || *calls[index] != expected {
			t.Errorf("function call %d = %+v, want %+v", index, calls[index], expected)
		}
	}
	last := events[len(events)-1]
	if last.kind() != "response.completed" {
		t.Fatalf("last event = %q, want response.completed", last.kind())
	}
	if output, _ := last.object(t, "response")["output"].([]any); len(output) != 3 {
		t.Errorf("terminal response has %d output items, want 3: %s", len(output), last.raw)
	}
}

func TestInteractionStreamKeepsParallelToolCallsApart(t *testing.T) {
	body := streamConversation(t, "/v1/interactions", `{
		"protocol_version":"v1","model":"default-chat",
		"output":{"modalities":["text"]},
		"input":[{"id":"msg_1","type":"message","message":{"role":"user","content":[{"type":"input_text","text":"Weather in SF and LA?"}]}}],
		"tools":[{"type":"function","function":{"name":"lookup","input_schema":{"type":"object"}}}]
	}`, parallelToolStream)

	arguments := map[string]string{}
	for _, event := range parseWireEvents(t, body) {
		if event.kind() == "interaction.failed" {
			t.Fatalf("interaction failed: %s", event.raw)
		}
		if event.kind() != "output_item.completed" {
			continue
		}
		if call, ok := event.object(t, "item")["function_call"].(map[string]any); ok {
			encoded, err := json.Marshal(call["arguments"])
			if err != nil {
				t.Fatal(err)
			}
			arguments[call["call_id"].(string)] = string(encoded)
		}
	}
	if arguments["call_a"] != wantCallArgumentsA || arguments["call_b"] != wantCallArgumentsB {
		t.Fatalf("completed call arguments = %v", arguments)
	}
}

func TestChatStreamPreservesToolCallIndexes(t *testing.T) {
	body := streamConversation(t, "/v1/chat/completions", `{
		"model":"default-chat","stream":true,
		"messages":[{"role":"user","content":"Weather in SF and LA?"}],
		"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]
	}`, parallelToolStream)

	arguments := map[int]string{}
	for _, event := range parseWireEvents(t, body) {
		choices, _ := event.data["choices"].([]any)
		for _, choice := range choices {
			delta, _ := choice.(map[string]any)["delta"].(map[string]any)
			calls, _ := delta["tool_calls"].([]any)
			for _, value := range calls {
				call := value.(map[string]any)
				index, ok := call["index"].(float64)
				if !ok {
					t.Fatalf("tool-call fragment has no index: %s", event.raw)
				}
				function, _ := call["function"].(map[string]any)
				fragment, _ := function["arguments"].(string)
				arguments[int(index)] += fragment
			}
		}
	}
	if arguments[0] != wantCallArgumentsA || arguments[1] != wantCallArgumentsB {
		t.Fatalf("reassembled arguments = %v", arguments)
	}
}
