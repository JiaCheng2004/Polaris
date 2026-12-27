package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// sse renders events the way the API does, naming each one after its type.
func sse(t *testing.T, events ...string) string {
	t.Helper()
	var body strings.Builder
	for _, event := range events {
		var kind struct{ Type string }
		if err := json.Unmarshal([]byte(event), &kind); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&body, "event: %s\ndata: %s\n\n", kind.Type, event)
	}
	return body.String()
}

func decodeAll(t *testing.T, events ...string) ([]modality.ChatChunk, error) {
	t.Helper()
	dst := make(chan modality.ChatChunk, len(events)+1)
	err := decodeStream(context.Background(), strings.NewReader(sse(t, events...)), testModel, dst)
	close(dst)
	var chunks []modality.ChatChunk
	for chunk := range dst {
		chunks = append(chunks, chunk)
	}
	return chunks, err
}

func TestDecodeStreamFoldsBlocksIntoChunks(t *testing.T) {
	t.Parallel()

	chunks, err := decodeAll(t,
		`{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":3,"cache_read_input_tokens":5000,"cache_creation":{"ephemeral_5m_input_tokens":40}}}}`,
		`{"type":"ping"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srv","name":"web_search","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"x\"}"}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"H"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"el"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"citations_delta","citation":{"type":"page_location","cited_text":"Hello","document_title":"Greetings","start_page_number":2,"end_page_number":3}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"lo"}}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"a","name":"lookup","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":""}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"n\":1}"}}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"b","name":"now","input":{}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5,"input_tokens":0,"output_tokens_details":{"thinking_tokens":2}}}`,
		`{"type":"message_stop"}`,
	)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var fragments []modality.ToolCallDelta
	for index, chunk := range chunks {
		if role := chunk.Choices[0].Delta.Role; (role == "assistant") != (index == 0) {
			t.Errorf("chunk %d has role %q", index, role)
		}
		if chunk.ID != "msg_1" || chunk.Model != testModel {
			t.Errorf("chunk %d = %+v", index, chunk)
		}
		text.WriteString(chunk.Choices[0].Delta.Content)
		fragments = append(fragments, chunk.Choices[0].Delta.ToolCalls...)
	}
	if text.String() != "Hello" {
		t.Errorf("text = %q", text.String())
	}
	if want := []modality.ToolCallDelta{
		{Index: 0, ID: "a", Type: "function", Function: modality.ToolCallFunctionDelta{Name: "lookup"}},
		{Index: 0, Function: modality.ToolCallFunctionDelta{Arguments: `{"n":1}`}},
		{Index: 1, ID: "b", Type: "function", Function: modality.ToolCallFunctionDelta{Name: "now"}},
	}; !reflect.DeepEqual(fragments, want) {
		t.Errorf("fragments = %+v, want %+v", fragments, want)
	}
	last := chunks[len(chunks)-1]
	want := modality.Usage{PromptTokens: 5043, CompletionTokens: 5, TotalTokens: 5048, CachedInputTokens: 5000, CacheWrite5mTokens: 40, ReasoningTokens: 2}
	if *last.Choices[0].FinishReason != "tool_calls" || *last.Usage != want {
		t.Errorf("terminal chunk = %+v usage %+v", last.Choices[0], last.Usage)
	}
	if citations := last.Choices[0].Citations; len(citations) != 1 || citations[0].Kind != "page" || citations[0].Title != "Greetings" || citations[0].Locator.PageStart != 2 {
		t.Errorf("citations = %+v", citations)
	}
}

func TestStreamsFailWhenTheProviderStopsEarly(t *testing.T) {
	t.Parallel()

	const (
		start = `{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":1}}}`
		text  = `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hi"}}`
	)
	for name, tc := range map[string]struct {
		events []string
		code   string
		class  apierror.Class
	}{
		"truncated":   {[]string{start, text}, "provider_incomplete_stream", apierror.ClassTransient},
		"overloaded":  {[]string{start, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`}, "", apierror.ClassTransient},
		"bad request": {[]string{start, `{"type":"error","error":{"type":"invalid_request_error","message":"too long"}}`}, "", apierror.ClassFinal},
		"bad key":     {[]string{`{"type":"error","error":{"type":"authentication_error","message":"no"}}`}, "provider_auth_failed", apierror.ClassAccount},
	} {
		t.Run(name, func(t *testing.T) {
			_, chatErr := decodeAll(t, tc.events...)
			nativeErr := decodeNativeStream(context.Background(), strings.NewReader(sse(t, tc.events...)), testModel, make(chan modality.NativeJSONStreamEvent, len(tc.events)))
			for surface, err := range map[string]error{"chat": chatErr, "native": nativeErr} {
				apiErr := apierror.From(err)
				if err == nil || apiErr.Class() != tc.class || tc.code != "" && apiErr.Code != tc.code {
					t.Errorf("%s error = %+v (class %v), want %q class %v", surface, apiErr, apiErr.Class(), tc.code, tc.class)
				}
			}
		})
	}
}

func TestStreamDeliversChunksOverHTTP(t *testing.T) {
	t.Parallel()

	body := sse(t,
		`{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":12}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Hello"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`,
		`{"type":"message_stop"}`)
	adapter := newTestAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Stream bool }
		if json.NewDecoder(r.Body).Decode(&payload) != nil || !payload.Stream {
			t.Error("request does not ask for a stream")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	})
	stream, err := adapter.Stream(context.Background(), userRequest("Hello"))
	if err != nil {
		t.Fatal(err)
	}
	var total int
	for chunk := range stream {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		if chunk.Usage != nil {
			total = chunk.Usage.TotalTokens
		}
	}
	if total != 19 {
		t.Fatalf("total tokens = %d, want 19", total)
	}
}

func TestNativeStreamForwardsEventsUnchanged(t *testing.T) {
	t.Parallel()

	const delta = `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"abc"}}`
	dst := make(chan modality.NativeJSONStreamEvent, 5)
	if err := decodeNativeStream(context.Background(), strings.NewReader(sse(t,
		`{"type":"message_start","message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":8,"cache_read_input_tokens":2}}}`,
		`{"type":"ping"}`,
		delta,
		`{"type":"message_delta","delta":{},"usage":{"output_tokens":4}}`,
		`{"type":"message_stop"}`,
	)), testModel, dst); err != nil {
		t.Fatal(err)
	}
	close(dst)
	var events []modality.NativeJSONStreamEvent
	for event := range dst {
		events = append(events, event)
	}
	if len(events) != 4 || events[3].Event != "message_stop" {
		t.Fatalf("events = %+v", events)
	}
	if !strings.Contains(string(events[0].Payload), `"model":"`+testModel+`"`) {
		t.Errorf("message_start keeps the provider's model name: %s", events[0].Payload)
	}
	if string(events[1].Payload) != delta {
		t.Errorf("content delta was rewritten: %s", events[1].Payload)
	}
	if usage := events[2].Usage; usage == nil || usage.PromptTokens != 10 || usage.CompletionTokens != 4 || usage.CachedInputTokens != 2 {
		t.Errorf("message_delta usage = %+v, want prompt tokens from message_start kept", usage)
	}
}

func TestCreateMessageRejectsIncompleteAnswers(t *testing.T) {
	t.Parallel()

	for name, answer := range map[string]string{
		"no ID":          `{"type":"message","role":"assistant","content":[]}`,
		"another object": `{"id":"msg_1","type":"error","role":"assistant","content":[]}`,
		"another role":   `{"id":"msg_1","type":"message","role":"user","content":[]}`,
		"no content":     `{"id":"msg_1","type":"message","role":"assistant"}`,
		"negative usage": `{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"output_tokens":-1}}`,
	} {
		adapter := newTestAdapter(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) })
		response, err := adapter.CreateMessage(context.Background(), json.RawMessage(`{"model":"alias","messages":[]}`), testModel, nil)
		if err == nil {
			t.Errorf("%s: response = %+v", name, response)
			continue
		}
		requireAPIError(t, err, "provider_invalid_response")
	}
}

func TestCreateMessageReplacesOnlyTheModel(t *testing.T) {
	t.Parallel()

	adapter := newTestAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		assertJSON(t, body, `{"model":"claude-sonnet-4-6","messages":[],"thinking":{"type":"adaptive"}}`)
		if betas := r.Header.Get("anthropic-beta"); betas != "a-1,b-2" {
			t.Errorf("betas = %q", betas)
		}
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":5,"output_tokens":2}}`)
	})
	response, err := adapter.CreateMessage(context.Background(), json.RawMessage(`{"model":"alias","messages":[],"thinking":{"type":"adaptive"}}`), testModel, []string{"a-1", "b-2"})
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, response.Payload, `{"id":"msg_1","type":"message","role":"assistant","model":"`+testModel+`","content":[],"usage":{"input_tokens":5,"output_tokens":2}}`)
	if response.Usage == nil || response.Usage.TotalTokens != 7 {
		t.Fatalf("usage = %+v", response.Usage)
	}
}
