package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const testModel = "ollama/gpt-oss:20b"

// newServer answers every request with reply and keeps the last one.
func newServer(t *testing.T, status int, reply string) (adapter *ChatAdapter, sent *json.RawMessage) {
	t.Helper()
	sent = new(json.RawMessage)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/picture" {
			_, _ = io.WriteString(w, "\x89PNG\r\n\x1a\n")
			return
		}
		if r.URL.Path != "/api/chat" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s with authorization %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		*sent, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(server.Close)
	return NewChatAdapter(NewClient(config.ProviderConfig{BaseURL: server.URL}), testModel, server.Client()), sent
}

func codeOf(err error) string {
	if apiErr, ok := errors.AsType[*apierror.APIError](err); ok {
		return apiErr.Code
	}
	return ""
}

func user(text string) modality.ChatMessage {
	return modality.ChatMessage{Role: "user", Content: modality.NewTextContent(text)}
}

func image(location string) modality.ContentPart {
	return modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: location}}
}

func TestComplete(t *testing.T) {
	adapter, sent := newServer(t, http.StatusOK, `{
		"model":"gpt-oss:20b","created_at":"2026-04-11T23:00:00Z","done":true,"done_reason":"stop",
		"message":{"role":"assistant","content":"Hello","thinking":"A greeting.","tool_calls":[
			{"id":"call_1","function":{"index":0,"name":"lookup","arguments":{"id":12345678901234567890}}},
			{"function":{"name":"now"}}
		]},
		"prompt_eval_count":10,"prompt_eval_cached_count":4,"eval_count":5}`)
	temperature := 0.0
	response, err := adapter.Complete(t.Context(), &modality.ChatRequest{
		Model: testModel,
		Messages: []modality.ChatMessage{
			{Role: "system", Content: modality.NewPartContent(modality.ContentPart{Type: "text", Text: "Be"}, modality.ContentPart{Type: "text", Text: "brief."})},
			{Role: "user", Content: modality.NewPartContent(modality.ContentPart{Type: "text", Text: "What is it?"}, image("data:image/png;base64,AQID"))},
			{Role: "assistant", ToolCalls: []modality.ToolCall{{ID: "a", Type: "function", Function: modality.ToolCallFunction{Name: "lookup", Arguments: `{"id":12345678901234567890}`}}}},
			{Role: "tool", ToolCallID: "a", Content: modality.NewTextContent("a cat")},
			{Role: "tool", ToolCallID: "b", Name: "other", Content: modality.NewTextContent("")},
		},
		Tools:       []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "lookup", Description: "Finds"}}},
		ToolChoice:  json.RawMessage(`"auto"`),
		Temperature: &temperature, MaxTokens: 9, Stop: []string{"END"},
		ResponseFormat: &modality.ResponseFormat{Type: "json_schema", JSONSchema: &modality.JSONSchemaWrapper{Schema: json.RawMessage(`{"type":"object"}`)}},
		Reasoning:      &modality.ReasoningOptions{Effort: "medium"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, *sent); err != nil {
		t.Fatal(err)
	}
	const want = `{"model":"gpt-oss:20b","messages":[` +
		`{"role":"system","content":"Be\nbrief."},` +
		`{"role":"user","content":"What is it?","images":["AQID"]},` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"a","function":{"name":"lookup","arguments":{"id":12345678901234567890}}}]},` +
		`{"role":"tool","content":"a cat","tool_name":"lookup","tool_call_id":"a"},` +
		`{"role":"tool","content":"","tool_name":"other","tool_call_id":"b"}],` +
		`"tools":[{"type":"function","function":{"name":"lookup","description":"Finds","parameters":{"type":"object","properties":{}}}}],` +
		`"format":{"type":"object"},"options":{"num_predict":9,"temperature":0,"stop":["END"]},"think":"medium","stream":false,"truncate":false,"shift":false}`
	if compact.String() != want {
		t.Errorf("request = %s\nwant      %s", compact.String(), want)
	}

	choice := response.Choices[0]
	if *choice.Message.Content.Text != "Hello" || choice.FinishReason != "tool_calls" || response.Model != testModel {
		t.Errorf("response = %+v", response)
	}
	calls := choice.Message.ToolCalls
	if len(calls) != 2 || calls[0].ID != "call_1" || calls[0].Function.Arguments != `{"id":12345678901234567890}` ||
		!strings.HasPrefix(calls[1].ID, "call_") || calls[1].Function.Arguments != "{}" {
		t.Errorf("tool calls = %+v", calls)
	}
	if want := (modality.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15, CachedInputTokens: 4, Source: modality.TokenCountSourceProviderReported}); response.Usage != want {
		t.Errorf("usage = %+v", response.Usage)
	}
}

func TestImagesAreDownloaded(t *testing.T) {
	adapter, sent := newServer(t, http.StatusOK, `{"done":true}`)
	location := strings.TrimSuffix(adapter.client.BaseURL(), "/api") + "/picture"
	request := &modality.ChatRequest{Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewPartContent(image(location))}}}
	response, err := adapter.Complete(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(*sent, []byte(`"images":["iVBORw0KGgo="]`)) {
		t.Errorf("request = %s", *sent)
	}
	if response.Usage != (modality.Usage{}) || response.Choices[0].FinishReason != "stop" {
		t.Errorf("response = %+v", response)
	}
}

func TestSettings(t *testing.T) {
	adapter := NewChatAdapter(nil, testModel, nil)
	for effort, want := range map[string]any{"minimal": "low", "low": "low", "high": "high", "xhigh": "high", "max": "high", "none": false, "": true} {
		payload, err := adapter.translateRequest(t.Context(), &modality.ChatRequest{Reasoning: &modality.ReasoningOptions{Effort: effort}}, true)
		if err != nil || payload.Think != want || !payload.Stream || payload.Model != "gpt-oss:20b" {
			t.Errorf("effort %q: payload = %+v, %v; want %v", effort, payload, err, want)
		}
	}
	payload, err := adapter.translateRequest(t.Context(), &modality.ChatRequest{
		Reasoning:      &modality.ReasoningOptions{BudgetTokens: 2000},
		ResponseFormat: &modality.ResponseFormat{Type: "json_object"},
		Tools:          []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "lookup"}}},
		ToolChoice:     json.RawMessage(`"none"`),
	}, false)
	if err != nil || payload.Think != true || string(payload.Format) != `"json"` || payload.Tools != nil {
		t.Errorf("payload = %+v, %v", payload, err)
	}
}

func TestRefusedRequests(t *testing.T) {
	adapter := NewChatAdapter(nil, testModel, nil)
	parts := func(part modality.ContentPart) []modality.ChatMessage {
		return []modality.ChatMessage{{Role: "user", Content: modality.NewPartContent(part)}}
	}
	for want, req := range map[string]modality.ChatRequest{
		"tool_choice_not_supported":  {ToolChoice: json.RawMessage(`"required"`)},
		"invalid_tool_choice":        {ToolChoice: json.RawMessage(`"sometimes"`)},
		"strict_tools_not_supported": {Tools: []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "f", Strict: true}}}},
		"hosted_tool_not_supported":  {Tools: []modality.ToolDefinition{{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "web_search"}}}},
		"missing_json_schema":        {ResponseFormat: &modality.ResponseFormat{Type: "json_schema"}},
		"invalid_response_format":    {ResponseFormat: &modality.ResponseFormat{Type: "xml"}},
		"invalid_image":              {Messages: parts(modality.ContentPart{Type: "image_url"})},
		"invalid_image_data_uri":     {Messages: parts(image("data:image/png;base64,@"))},
		"invalid_content_part":       {Messages: parts(modality.ContentPart{Type: "input_audio"})},
	} {
		if _, err := adapter.translateRequest(t.Context(), &req, false); codeOf(err) != want {
			t.Errorf("error = %v, want code %s", err, want)
		}
	}
}

func TestCompleteFailures(t *testing.T) {
	for _, test := range []struct {
		name, reply, want string
		status            int
	}{
		{"unknown model", `{"error":"model 'gpt-oss:20b' not found"}`, "provider_model_unavailable", http.StatusNotFound},
		{"busy", `{"error":"server busy"}`, "provider_server_error", http.StatusServiceUnavailable},
		{"too long", `{"error":"the input length exceeds the context length"}`, "provider_bad_request", http.StatusBadRequest},
		{"unfinished", `{"message":{"content":"Hel"}}`, "provider_invalid_response", http.StatusOK},
		{"negative usage", `{"done":true,"eval_count":-1}`, "provider_invalid_response", http.StatusOK},
		{"nameless call", `{"done":true,"message":{"tool_calls":[{"function":{}}]}}`, "provider_invalid_response", http.StatusOK},
	} {
		adapter, _ := newServer(t, test.status, test.reply)
		if _, err := adapter.Complete(t.Context(), &modality.ChatRequest{Messages: []modality.ChatMessage{user("Hi")}}); codeOf(err) != test.want {
			t.Errorf("%s: error = %v, want code %s", test.name, err, test.want)
		}
	}
}

func TestStream(t *testing.T) {
	adapter, sent := newServer(t, http.StatusOK, `{"message":{"role":"assistant","content":"","thinking":"Hm"}}
{"message":{"role":"assistant","content":"","thinking":"m."}}

{"message":{"role":"assistant","content":"Checking"}}
{"message":{"role":"assistant","content":"","tool_calls":[{"id":"a","function":{"name":"lookup","arguments":{"n":1}}},{"id":"b","function":{"name":"now"}}]}}
{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c","function":{"name":"now","arguments":{}}}]}}
{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}
`)
	stream, err := adapter.Stream(t.Context(), &modality.ChatRequest{Model: testModel, Messages: []modality.ChatMessage{user("Hi")}, Stream: true})
	if err != nil {
		t.Fatal(err)
	}
	var chunks []modality.ChatChunk
	var calls []modality.ToolCallDelta
	for chunk := range stream {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		chunks = append(chunks, chunk)
		calls = append(calls, chunk.Choices[0].Delta.ToolCalls...)
	}
	if !bytes.Contains(*sent, []byte(`"stream":true`)) {
		t.Errorf("request = %s", *sent)
	}
	if len(chunks) != 5 || chunks[0].Choices[0].Delta.Role != "assistant" || chunks[1].Choices[0].Delta.Role != "" || chunks[1].Choices[0].Delta.Content != "Checking" {
		t.Fatalf("chunks = %+v", chunks)
	}
	if want := []modality.ToolCallDelta{
		{Index: 0, ID: "a", Type: "function", Function: modality.ToolCallFunctionDelta{Name: "lookup", Arguments: `{"n":1}`}},
		{Index: 1, ID: "b", Type: "function", Function: modality.ToolCallFunctionDelta{Name: "now", Arguments: "{}"}},
		{Index: 2, ID: "c", Type: "function", Function: modality.ToolCallFunctionDelta{Name: "now", Arguments: "{}"}},
	}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls = %+v", calls)
	}
	if last := chunks[4]; *last.Choices[0].FinishReason != "tool_calls" || last.Usage.TotalTokens != 15 || last.Model != testModel || last.ID != chunks[0].ID {
		t.Errorf("last chunk = %+v", last)
	}
}

func TestStreamFailures(t *testing.T) {
	const start = `{"message":{"content":"Hel"}}` + "\n"
	for name, test := range map[string]struct {
		body io.Reader
		want string
	}{
		"cut off":      {strings.NewReader(start), "provider_incomplete_stream"},
		"reported":     {strings.NewReader(start + `{"error":"the model runner has stopped"}`), "provider_stream_error"},
		"not JSON":     {strings.NewReader(start + `{"message":`), "provider_stream_error"},
		"invalid":      {strings.NewReader(start + `{"done":true,"eval_count":-1}`), "provider_invalid_response"},
		"disconnected": {io.MultiReader(strings.NewReader(start), iotest.ErrReader(io.ErrUnexpectedEOF)), "provider_transport_error"},
		"endless line": {strings.NewReader(start + strings.Repeat(" ", maxStreamLineBytes+1)), "provider_response_too_large"},
	} {
		stream := make(chan modality.ChatChunk, 2)
		if err := decodeStream(context.Background(), test.body, testModel, stream); codeOf(err) != test.want {
			t.Errorf("%s: error = %v (%s), want code %s", name, err, codeOf(err), test.want)
		}
		if len(stream) != 1 {
			t.Errorf("%s: %d chunks before the failure, want 1", name, len(stream))
		}
	}
}
