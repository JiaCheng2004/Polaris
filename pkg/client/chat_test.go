package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestCreateChatCompletion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("unexpected Authorization header %q", got)
		}

		var payload ChatCompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if payload.Model != "default-chat" || payload.Stream {
			t.Fatalf("unexpected payload %#v", payload)
		}
		if len(payload.Messages) != 1 || len(payload.Messages[0].Content.Parts) != 2 {
			t.Fatalf("expected multipart chat content, got %#v", payload.Messages)
		}
		if payload.Messages[0].Content.Parts[1].File == nil || payload.Messages[0].Content.Parts[1].File.FileID != "pl_file_test" {
			t.Fatalf("expected file content part, got %#v", payload.Messages[0].Content.Parts[1])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-1",
			"object":"chat.completion",
			"created":1744329600,
			"model":"openai/gpt-6.2-sol",
			"choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14,"cached_input_tokens":3,"reasoning_tokens":2,"source":"provider_reported"}
		}`))
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, WithAPIKey("secret"))
	response, err := client.CreateChatCompletion(context.Background(), &ChatCompletionRequest{
		Model: "default-chat",
		Messages: []ChatMessage{{
			Role: "user",
			Content: NewPartContent(
				ContentPart{Type: "text", Text: "Hello"},
				ContentPart{Type: "file", File: &FilePart{FileID: "pl_file_test", MimeType: "image/png", Filename: "pixel.png"}},
			),
		}},
		Stream: true,
	})
	if err != nil {
		t.Fatalf("CreateChatCompletion() error = %v", err)
	}
	if response.Model != "openai/gpt-6.2-sol" || response.Usage.TotalTokens != 14 {
		t.Fatalf("unexpected response %#v", response)
	}
	if response.Usage.Source != "provider_reported" {
		t.Fatalf("unexpected usage source %#v", response.Usage)
	}
	if response.Usage.CachedInputTokens != 3 || response.Usage.ReasoningTokens != 2 {
		t.Fatalf("unexpected extended usage %#v", response.Usage)
	}
}

func TestStreamChatCompletion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("unexpected Authorization header %q", got)
		}

		var payload ChatCompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if !payload.Stream {
			t.Fatalf("expected streaming payload")
		}

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1744329600,\"model\":\"openai/gpt-6.2-sol\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Hello\"},\"finish_reason\":null}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1744329601,\"model\":\"openai/gpt-6.2-sol\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4,\"total_tokens\":13,\"source\":\"provider_reported\"}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, WithAPIKey("secret"))
	stream, err := client.StreamChatCompletion(context.Background(), &ChatCompletionRequest{
		Model:    "default-chat",
		Messages: []ChatMessage{{Role: "user", Content: NewTextContent("Hello")}},
	})
	if err != nil {
		t.Fatalf("StreamChatCompletion() error = %v", err)
	}
	defer func() {
		_ = stream.Close()
	}()

	var chunks []ChatCompletionChunk
	for stream.Next() {
		chunks = append(chunks, stream.Chunk())
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream.Err() = %v", err)
	}
	if len(chunks) != 2 {
		t.Fatalf("expected 2 chunks, got %d", len(chunks))
	}
	if chunks[0].Choices[0].Delta.Content != "Hello" {
		t.Fatalf("unexpected first chunk %#v", chunks[0])
	}
	if chunks[1].Usage == nil || chunks[1].Usage.TotalTokens != 13 {
		t.Fatalf("unexpected final chunk %#v", chunks[1])
	}
	if chunks[1].Usage.Source != "provider_reported" {
		t.Fatalf("unexpected usage source %#v", chunks[1].Usage)
	}
}

func TestStreamChatCompletionSurfacesProviderErrorFrame(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"upstream exploded\",\"type\":\"provider_error\",\"code\":\"provider_stream_error\"}}\n\n"))
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	stream, err := client.StreamChatCompletion(context.Background(), &ChatCompletionRequest{
		Model:    "default-chat",
		Messages: []ChatMessage{{Role: "user", Content: NewTextContent("Hello")}},
	})
	if err != nil {
		t.Fatalf("StreamChatCompletion() error = %v", err)
	}
	defer func() {
		_ = stream.Close()
	}()

	if stream.Next() {
		t.Fatalf("expected stream to stop on provider error")
	}

	var apiErr *APIError
	if !errors.As(stream.Err(), &apiErr) {
		t.Fatalf("expected APIError, got %T", stream.Err())
	}
	if apiErr.Code != "provider_stream_error" || !strings.Contains(apiErr.Message, "upstream exploded") {
		t.Fatalf("unexpected APIError %#v", apiErr)
	}
}

func TestStreamChatCompletionRejectsWrongContentType(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	_, err := client.StreamChatCompletion(context.Background(), &ChatCompletionRequest{Model: "default-chat"})
	if err == nil || !strings.Contains(err.Error(), "Content-Type") {
		t.Fatalf("StreamChatCompletion() error = %v", err)
	}
}

func TestReadSSEPayloadRejectsOversizedEvent(t *testing.T) {
	reader := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 65)), 8)
	if _, err := readBoundedSSELine(reader, 64); !errors.Is(err, errSSEEventTooLarge) {
		t.Fatalf("readBoundedSSELine() error = %v, want errSSEEventTooLarge", err)
	}
}

func TestChatStreamRequiresFinishReasonBeforeTransportTermination(t *testing.T) {
	t.Parallel()
	for name, wire := range map[string]string{
		"eof":  chunkFrameForGoTest("partial", "null"),
		"done": chunkFrameForGoTest("partial", "null") + "data: [DONE]\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stream := newChatStreamForTest(wire)
			if !stream.Next() {
				t.Fatalf("first Next() = false: %v", stream.Err())
			}
			if stream.Next() {
				t.Fatal("premature termination yielded another chunk")
			}
			if !errors.Is(stream.Err(), io.ErrUnexpectedEOF) {
				t.Fatalf("stream.Err() = %v, want io.ErrUnexpectedEOF", stream.Err())
			}
		})
	}
}

func TestChatStreamAcceptsEOFAfterFinishReason(t *testing.T) {
	t.Parallel()
	stream := newChatStreamForTest(chunkFrameForGoTest("", `"stop"`))
	if !stream.Next() || stream.Chunk().Choices[0].FinishReason == nil {
		t.Fatalf("terminal chunk = %#v, err=%v", stream.Chunk(), stream.Err())
	}
	next := stream.Next()
	if next || stream.Err() != nil {
		t.Fatalf("terminal EOF: next=%t err=%v", next, stream.Err())
	}
}

func TestChatStreamDoesNotEndAtEmptyFinishReason(t *testing.T) {
	t.Parallel()
	stream := newChatStreamForTest(chunkFrameForGoTest("text", `""`))
	if !stream.Next() || stream.Next() || !errors.Is(stream.Err(), io.ErrUnexpectedEOF) {
		t.Fatalf("empty finish_reason: err=%v", stream.Err())
	}
}

func TestChatStreamDeliversChunksAfterFinishReason(t *testing.T) {
	t.Parallel()
	stream := newChatStreamForTest(chunkFrameForGoTest("a", `"stop"`) + chunkFrameForGoTest("b", "null") + "data: [DONE]\n\n")
	content := ""
	for stream.Next() {
		content += stream.Chunk().Choices[0].Delta.Content
	}
	if stream.Err() != nil || content != "ab" {
		t.Fatalf("content = %q, err = %v", content, stream.Err())
	}
}

func TestChatStreamWaitsForEveryChoice(t *testing.T) {
	t.Parallel()
	const first = `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"},{"index":1,"delta":{"content":"x"},"finish_reason":null}]}` + "\n\n"
	const second = `data: {"choices":[{"index":1,"delta":{},"finish_reason":"length"}]}` + "\n\n"
	for wire, complete := range map[string]bool{first: false, first + second: true, "": false} {
		stream := newChatStreamForTest(wire + "data: [DONE]\n\n")
		for stream.Next() {
		}
		if complete != (stream.Err() == nil) {
			t.Errorf("complete = %t, err = %v", complete, stream.Err())
		}
	}
}

func TestChatStreamAssemblesToolCallFragments(t *testing.T) {
	t.Parallel()
	stream := newChatStreamForTest(`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"lookup","arguments":""},"extra_content":{"google":{"thought_signature":"c2ln"}}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"lookup","arguments":"{}"}},{"index":0,"function":{"arguments":"{\"city\":"}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"SF\"}"}}],"refusal":"no"},"finish_reason":"tool_calls"}]}

`)
	names, arguments, extraContent, refusal := map[int]string{}, map[int]string{}, map[int]string{}, ""
	for stream.Next() {
		delta := stream.Chunk().Choices[0].Delta
		refusal += delta.Refusal
		for _, call := range delta.ToolCalls {
			names[call.Index] += call.ID + call.Function.Name
			arguments[call.Index] += call.Function.Arguments
			extraContent[call.Index] += string(call.ExtraContent)
		}
	}
	if stream.Err() != nil || names[0] != "call_alookup" || names[1] != "call_blookup" ||
		arguments[0] != `{"city":"SF"}` || arguments[1] != "{}" || refusal != "no" {
		t.Fatalf("names = %v, arguments = %v, refusal = %q, err = %v", names, arguments, refusal, stream.Err())
	}
	if extraContent[0] != `{"google":{"thought_signature":"c2ln"}}` || extraContent[1] != "" {
		t.Fatalf("extra content = %v", extraContent)
	}
}

func TestChatStreamDeliversCitationsWithTheFinishReason(t *testing.T) {
	t.Parallel()
	stream := newChatStreamForTest(chunkFrameForGoTest("Paris", "null") +
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop","citations":[{"kind":"web","title":"Atlas","url":"https://example.com/atlas","locator":{"start_char":0,"end_char":5}}]}]}` + "\n\n")
	var citations []ChatCitation
	for stream.Next() {
		citations = append(citations, stream.Chunk().Choices[0].Citations...)
	}
	want := []ChatCitation{{Kind: "web", Title: "Atlas", URL: "https://example.com/atlas", Locator: &ChatCitationLocator{EndChar: 5}}}
	if stream.Err() != nil || !reflect.DeepEqual(citations, want) {
		t.Fatalf("citations = %#v, err = %v", citations, stream.Err())
	}
}

// Gemini refuses a tool call that comes back without its thought signature.
func TestToolCallsReturnUnchanged(t *testing.T) {
	t.Parallel()
	const calls = `[{"id":"call_a","type":"function","function":{"name":"lookup","arguments":"{\"id\":1}"},"extra_content":{"google":{"thought_signature":"c2ln"}}},` +
		`{"id":"call_b","type":"function","function":{"name":"lookup","arguments":"{}"}}]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				ToolCalls json.RawMessage `json:"tool_calls"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode the request: %v", err)
		}
		if len(request.Messages) == 3 && string(request.Messages[1].ToolCalls) != calls {
			t.Errorf("tool calls = %s", request.Messages[1].ToolCalls)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":` + calls + `},"finish_reason":"tool_calls"}]}`))
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	request := &ChatCompletionRequest{Model: "m", Messages: []ChatMessage{{Role: "user", Content: NewTextContent("Look it up.")}}}
	response, err := client.CreateChatCompletion(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	answer := response.Choices[0].Message
	request.Messages = append(request.Messages, answer, ChatMessage{Role: "tool", ToolCallID: answer.ToolCalls[0].ID, Content: NewTextContent("found")})
	if _, err := client.CreateChatCompletion(context.Background(), request); err != nil {
		t.Fatal(err)
	}
}

func newChatStreamForTest(wire string) *ChatStream {
	return newChatStream(testEventStream(strings.NewReader(wire)))
}

func chunkFrameForGoTest(content string, finishReason string) string {
	return `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"` + content + `"},"finish_reason":` + finishReason + `}]}` + "\n\n"
}
