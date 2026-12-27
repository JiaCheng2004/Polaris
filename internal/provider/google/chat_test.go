package google

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestComplete(t *testing.T) {
	server := newAPI(t, http.StatusOK, `{
		"responseId":"resp-1",
		"candidates":[{
			"content":{"role":"model","parts":[
				{"text":"Thinking about it.","thought":true},
				{"text":"Hello"},{"text":"\n\n"},{"text":"World"},
				{"thoughtSignature":"c2ln","functionCall":{"id":"call_1","name":"lookup","args":{"id":12345678901234567890}}},
				{"functionCall":{"name":"now"}}
			]},
			"finishReason":"STOP",
			"groundingMetadata":{
				"webSearchQueries":["polaris"," "],
				"groundingChunks":[{"web":{"uri":"https://example.com","title":"Example"}},{"retrievedContext":{}}],
				"searchEntryPoint":{"renderedContent":"<div></div>"}
			}
		}],
		"usageMetadata":{"promptTokenCount":12,"toolUsePromptTokenCount":3,"candidatesTokenCount":7,"thoughtsTokenCount":5,"cachedContentTokenCount":4,"totalTokenCount":27}
	}`)
	adapter := NewChatAdapter(server.Client, "google/gemini-4-neon")
	response, err := adapter.Complete(t.Context(), &modality.ChatRequest{Model: "google/gemini-4-neon", Messages: []modality.ChatMessage{user("Hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if server.path != "/v1beta/models/gemini-4-neon:generateContent" || server.key != "key" {
		t.Errorf("request path = %q, key = %q", server.path, server.key)
	}
	choice := response.Choices[0]
	if *choice.Message.Content.Text != "Hello\n\nWorld" || choice.FinishReason != "tool_calls" {
		t.Errorf("text = %q, finish reason = %q", *choice.Message.Content.Text, choice.FinishReason)
	}
	calls := choice.Message.ToolCalls
	if len(calls) != 2 || calls[0].ID != "call_1" || calls[0].Function.Arguments != `{"id":12345678901234567890}` ||
		string(calls[0].ExtraContent) != `{"google":{"thought_signature":"c2ln"}}` {
		t.Fatalf("tool calls = %+v", calls)
	}
	if !strings.HasPrefix(calls[1].ID, "call_") || calls[1].Function.Arguments != "{}" || calls[1].ExtraContent != nil {
		t.Errorf("second call = %+v", calls[1])
	}
	if len(choice.Citations) != 3 || choice.Citations[0].Title != "polaris" || choice.Citations[1].URL != "https://example.com" || string(choice.Citations[2].RawMeta) != `{"renderedContent":"<div></div>"}` {
		t.Errorf("citations = %+v", choice.Citations)
	}
	want := modality.Usage{PromptTokens: 15, CompletionTokens: 12, TotalTokens: 27, CachedInputTokens: 4, ReasoningTokens: 5, Source: modality.TokenCountSourceProviderReported}
	if response.Usage != want || response.Model != "google/gemini-4-neon" || response.ID != "resp-1" {
		t.Errorf("response = %+v", response)
	}
}

func TestFinishReasons(t *testing.T) {
	for reason, want := range map[string]string{
		"STOP": "stop", "MAX_TOKENS": "length", "CONTINUATION": "length", "SAFETY": "content_filter", "SPII": "content_filter",
	} {
		if got, err := finishReason(reason, false); got != want || err != nil {
			t.Errorf("%s = %q, %v; want %q", reason, got, err, want)
		}
	}
	for reason, want := range map[string]string{
		"": "provider_invalid_response", "MALFORMED_FUNCTION_CALL": "provider_generation_failed", "NEW_REASON": "provider_generation_failed",
	} {
		_, err := finishReason(reason, true)
		if codeOf(err) != want {
			t.Errorf("%q: error = %v, want code %s", reason, err, want)
		}
	}
}

func TestCompleteFailures(t *testing.T) {
	for _, test := range []struct {
		name, reply, want string
		status            int
	}{
		{"unfinished", `{"candidates":[{"content":{"parts":[{"text":"x"}]}}]}`, "provider_invalid_response", http.StatusOK},
		{"no candidate", `{}`, "provider_invalid_response", http.StatusOK},
		{"negative usage", `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"thoughtsTokenCount":-1}}`, "provider_invalid_response", http.StatusOK},
		{"broken tool call", `{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}]}`, "provider_generation_failed", http.StatusOK},
		{"unknown key", `{"error":{"code":401,"message":"bad key","status":"UNAUTHENTICATED"}}`, "provider_auth_failed", http.StatusUnauthorized},
	} {
		t.Run(test.name, func(t *testing.T) {
			adapter := NewChatAdapter(newAPI(t, test.status, test.reply).Client, "google/"+latestModel)
			if _, err := adapter.Complete(t.Context(), &modality.ChatRequest{Messages: []modality.ChatMessage{user("Hi")}}); codeOf(err) != test.want {
				t.Errorf("error = %v, want code %s", err, test.want)
			}
		})
	}
}

func TestRefusedPromptIsAnAnswer(t *testing.T) {
	const refusal = `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":3,"totalTokenCount":3}}`
	adapter := NewChatAdapter(newAPI(t, http.StatusOK, refusal).Client, "google/"+latestModel)
	response, err := adapter.Complete(t.Context(), &modality.ChatRequest{Messages: []modality.ChatMessage{user("Hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Choices[0].FinishReason != "content_filter" || response.Usage.PromptTokens != 3 || response.ID != "" {
		t.Errorf("response = %+v", response)
	}
	chunks, err := decodeEvents(refusal)
	if err != nil || len(chunks) != 1 || *chunks[0].Choices[0].FinishReason != "content_filter" || chunks[0].Choices[0].Delta.Role != "assistant" {
		t.Errorf("chunks = %+v, error = %v", chunks, err)
	}
}

func TestCountTokens(t *testing.T) {
	server := newAPI(t, http.StatusOK, `{"totalTokens":21}`)
	result, err := NewChatAdapter(server.Client, "google/gemini-4-neon").CountTokens(t.Context(), &modality.ChatRequest{Messages: []modality.ChatMessage{
		{Role: "system", Content: modality.NewTextContent("Be brief.")}, user("Hi"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if server.path != "/v1beta/models/gemini-4-neon:countTokens" || result.InputTokens != 21 || result.Source != modality.TokenCountSourceProviderReported {
		t.Errorf("path = %q, result = %+v", server.path, result)
	}
	assertJSON(t, server.body, `{"generateContentRequest":{
		"model":"models/gemini-4-neon",
		"systemInstruction":{"parts":[{"text":"Be brief."}]},
		"contents":[{"role":"user","parts":[{"text":"Hi"}]}]
	}}`)

	server = newAPI(t, http.StatusOK, `{"totalTokens":-1}`)
	if _, err := NewChatAdapter(server.Client, "google/gemini-4-neon").CountTokens(t.Context(), &modality.ChatRequest{}); codeOf(err) != "provider_invalid_response" {
		t.Errorf("negative count: %v", err)
	}
}

func TestStreamDeliversChunksOverHTTP(t *testing.T) {
	server := newAPI(t, http.StatusOK, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Hello\"}]},\"finishReason\":\"STOP\"}]}\r\n\r\n")
	stream, err := NewChatAdapter(server.Client, "google/gemini-4-neon").Stream(t.Context(), &modality.ChatRequest{Messages: []modality.ChatMessage{user("Hi")}})
	if err != nil {
		t.Fatal(err)
	}
	var text string
	var last modality.ChatChunk
	for last = range stream {
		if last.Err != nil {
			t.Fatal(last.Err)
		}
		text += last.Choices[0].Delta.Content
	}
	if server.path != "/v1beta/models/gemini-4-neon:streamGenerateContent" || server.query != "alt=sse" {
		t.Errorf("path = %q, query = %q", server.path, server.query)
	}
	if text != "Hello" || last.Choices[0].FinishReason == nil || last.Model != "google/gemini-4-neon" {
		t.Errorf("text = %q, last chunk = %+v", text, last)
	}
}

func TestStreamEndsWithTheBody(t *testing.T) {
	// Every event repeats the usage so far, and some models the finish reason.
	first := `{"responseId":"r","candidates":[{"content":{"parts":[{"text":"hel"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`
	second := `{"candidates":[{"content":{"parts":[{"text":"lo"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q"],"searchEntryPoint":null}}]}`
	third := `{"responseId":"r","usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"thoughtsTokenCount":4,"cachedContentTokenCount":1,"totalTokenCount":7}}`
	chunks, err := decodeEvents(first, second, third)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 3 || chunks[0].Choices[0].Delta.Role != "assistant" || chunks[1].Choices[0].Delta.Role != "" ||
		chunks[0].Choices[0].Delta.Content != "hel" || chunks[1].Choices[0].Delta.Content != "lo" ||
		chunks[0].Choices[0].FinishReason != nil || chunks[1].Usage != nil {
		t.Fatalf("chunks = %+v", chunks)
	}
	for _, chunk := range chunks {
		if chunk.ID != "r" {
			t.Errorf("ID = %q", chunk.ID)
		}
	}
	last := chunks[2]
	want := modality.Usage{PromptTokens: 1, CompletionTokens: 6, TotalTokens: 7, CachedInputTokens: 1, ReasoningTokens: 4, Source: modality.TokenCountSourceProviderReported}
	if *last.Choices[0].FinishReason != "stop" || *last.Usage != want || len(last.Choices[0].Citations) != 1 {
		t.Errorf("last chunk = %+v, usage = %+v", last, last.Usage)
	}
}

func TestStreamNumbersToolCallsAcrossEvents(t *testing.T) {
	chunks, err := decodeEvents(
		`{"responseId":"r","candidates":[{"content":{"parts":[{"text":"considering","thought":true},{"thoughtSignature":"c2ln","functionCall":{"id":"a","name":"lookup","args":{"id":12345678901234567890}}}]}}]}`,
		`{"responseId":"r","candidates":[{"content":{"parts":[{"functionCall":{"id":"b","name":"now"}}]},"finishReason":"STOP"}]}`,
	)
	if err != nil {
		t.Fatal(err)
	}
	var calls []modality.ToolCallDelta
	for _, chunk := range chunks {
		if chunk.Choices[0].Delta.Content != "" {
			t.Errorf("reasoning leaked into the answer: %q", chunk.Choices[0].Delta.Content)
		}
		calls = append(calls, chunk.Choices[0].Delta.ToolCalls...)
	}
	if want := []modality.ToolCallDelta{
		{Index: 0, ID: "a", Type: "function", Function: modality.ToolCallFunctionDelta{Name: "lookup", Arguments: `{"id":12345678901234567890}`}, ExtraContent: []byte(`{"google":{"thought_signature":"c2ln"}}`)},
		{Index: 1, ID: "b", Type: "function", Function: modality.ToolCallFunctionDelta{Name: "now", Arguments: "{}"}},
	}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls = %+v, want %+v", calls, want)
	}
	if reason := chunks[len(chunks)-1].Choices[0].FinishReason; reason == nil || *reason != "tool_calls" {
		t.Errorf("finish reason = %v", reason)
	}
}

func TestStreamFailures(t *testing.T) {
	const partial = `{"candidates":[{"content":{"parts":[{"text":"Hel"}]}}]}`
	for _, test := range []struct {
		name, last, want string
	}{
		{"cut off", `{"usageMetadata":{"promptTokenCount":1}}`, "provider_incomplete_stream"},
		{"not JSON", `{"candidates":`, "provider_stream_error"},
		{"overloaded", `{"error":{"code":503,"message":"overloaded","status":"UNAVAILABLE"}}`, "provider_server_error"},
		{"quota", `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`, "resource_exhausted"},
		{"broken tool call", `{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}]}`, "provider_generation_failed"},
		{"negative usage", `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":-1}}`, "provider_invalid_response"},
	} {
		t.Run(test.name, func(t *testing.T) {
			chunks, err := decodeEvents(partial, test.last)
			if codeOf(err) != test.want {
				t.Errorf("error = %v, want code %s", err, test.want)
			}
			if len(chunks) != 1 || slices.ContainsFunc(chunks, func(chunk modality.ChatChunk) bool { return chunk.Choices[0].FinishReason != nil }) {
				t.Errorf("chunks = %+v, want only the text", chunks)
			}
		})
	}
}
