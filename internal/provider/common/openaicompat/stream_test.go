package openaicompat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	helloChunk  = `data: {"id":"c","choices":[{"index":0,"delta":{"content":"hello"}}]}` + "\n\n"
	finishChunk = `data: {"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	doneMarker  = "data: [DONE]\n\n"
)

func decode(body string) ([]modality.ChatChunk, error) {
	dst := make(chan modality.ChatChunk, 64)
	err := DecodeStream(context.Background(), "Test", strings.NewReader(body), "test/model", dst)
	close(dst)
	var chunks []modality.ChatChunk
	for chunk := range dst {
		chunks = append(chunks, chunk)
	}
	return chunks, err
}

func TestDecodeStreamKnowsWhenAStreamIsComplete(t *testing.T) {
	t.Parallel()

	second := `data: {"id":"c","choices":[{"index":1,"delta":{"content":"other"}}]}` + "\n\n"
	for name, tc := range map[string]struct {
		body     string
		complete bool
	}{
		"done marker":                        {helloChunk + finishChunk + doneMarker, true},
		"done marker without finish reason":  {helloChunk + doneMarker, true},
		"finish reason without done marker":  {helloChunk + finishChunk, true},
		"usage after the finish reason":      {helloChunk + finishChunk + `data: {"choices":[],"usage":{"prompt_tokens":1}}` + "\n\n", true},
		"closed after the first event":       {helloChunk, false},
		"closed with one choice unfinished":  {helloChunk + second + finishChunk, false},
		"closed before any choice":           {`data: {"id":"c","choices":[]}` + "\n\n", false},
		"closed at once":                     {"", false},
		"empty finish reason is not the end": {`data: {"id":"c","choices":[{"index":0,"delta":{"content":"a"},"finish_reason":""}]}` + "\n\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := decode(tc.body)
			if tc.complete {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantError(t, err, http.StatusBadGateway, "provider_incomplete_stream", apierror.ClassTransient)
		})
	}
}

// Azure sends what its content filter found in chunks of their own, around the answer.
func TestDecodeStreamWithAnnotations(t *testing.T) {
	t.Parallel()

	const (
		prompt = `data: {"id":"","object":"","created":0,"model":"","prompt_filter_results":[{"prompt_index":0}],"choices":[],"usage":null}` + "\n\n"
		answer = `data: {"id":"","object":"","created":0,"model":"","choices":[{"index":0,"finish_reason":null,"content_filter_results":{}}],"usage":null}` + "\n\n"
	)
	chunks, err := decode(prompt + helloChunk + answer + finishChunk + answer + doneMarker)
	if err != nil || len(chunks) != 4 || chunks[0].ID != "c" || chunks[0].Choices[0].Delta.Content != "hello" {
		t.Errorf("chunks = %+v, %v", chunks, err)
	}
}

func TestDecodeStreamCanonicalizesChunks(t *testing.T) {
	t.Parallel()

	chunks, err := decode(`data: {"id":"c","model":"wire-name","choices":[{"index":0,"delta":{"role":"assistant","content":[{"type":"thinking","thinking":[]},{"type":"text","text":"hi"}]}}]}` + "\n\n" +
		`data: {"id":"c","choices":[{"index":0,"delta":{"refusal":"no"},"finish_reason":"stop"}]}` + "\n\n" +
		`data: {"id":"c","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":6,"completion_tokens_details":{"reasoning_tokens":3}}}` + "\n\n" + doneMarker)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 3 {
		t.Fatalf("chunks = %#v", chunks)
	}
	first, second, last := chunks[0], chunks[1], chunks[2]
	if first.Model != "test/model" || first.Object != "chat.completion.chunk" || first.Created == 0 {
		t.Errorf("first chunk = %#v", first)
	}
	if delta := first.Choices[0].Delta; delta.Role != "assistant" || delta.Content != "hi" {
		t.Errorf("first delta = %#v", delta)
	}
	if choice := second.Choices[0]; choice.Delta.Refusal != "no" || *choice.FinishReason != "stop" {
		t.Errorf("second choice = %#v", choice)
	}
	if usage := last.Usage; usage == nil || usage.CompletionTokens != 5 || usage.ReasoningTokens != 3 || usage.TotalTokens != 6 {
		t.Errorf("usage = %#v", usage)
	}
}

func TestDecodeStreamTranslatesFinishReasons(t *testing.T) {
	t.Parallel()

	// xAI may send end_turn in chunks that are not the last one.
	chunks, err := decode(`data: {"choices":[{"delta":{"content":"a"},"finish_reason":"end_turn"}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"content":"b"},"finish_reason":"eos"}]}` + "\n\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 2 || chunks[0].Choices[0].FinishReason != nil || *chunks[1].Choices[0].FinishReason != "stop" {
		t.Errorf("chunks = %#v", chunks)
	}

	if _, err := decode(`data: {"choices":[{"delta":{"content":"a"},"finish_reason":"end_turn"}]}` + "\n\n"); err == nil {
		t.Error("a stream that stops after end_turn was taken for a complete one")
	}
}

func TestDecodeStreamReportsFailures(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		event  string
		status int
		code   string
		class  apierror.Class
	}{
		"error object": {
			`{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit_exceeded"}}`,
			http.StatusTooManyRequests, "rate_limit_exceeded", apierror.ClassTransient,
		},
		"numeric code beside an empty choice": {
			`{"id":"c","choices":[{"index":0,"delta":{"content":""},"finish_reason":"error"}],"error":{"code":502,"message":"upstream died"}}`,
			http.StatusBadGateway, "provider_server_error", apierror.ClassTransient,
		},
		"members without the object": {
			`{"object":"error","message":"too long","type":"invalid_request_error","code":"context_length_exceeded"}`,
			http.StatusBadRequest, "context_length_exceeded", apierror.ClassFinal,
		},
		"error in the choice": {
			`{"choices":[{"index":0,"delta":{},"error":{"code":429,"message":"slow down"}}]}`,
			http.StatusTooManyRequests, "provider_rate_limit", apierror.ClassTransient,
		},
		"finish reason error": {
			`{"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`,
			http.StatusBadGateway, "provider_stream_error", apierror.ClassTransient,
		},
		"not JSON": {
			`{"choices":[`,
			http.StatusBadGateway, "provider_stream_error", apierror.ClassTransient,
		},
		"oversized event": {
			strings.Repeat("x", transport.DefaultMaxSSEEventBytes+1),
			http.StatusBadGateway, "provider_response_too_large", apierror.ClassTransient,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			chunks, err := decode(helloChunk + "data: " + tc.event + "\n\n" + doneMarker)
			wantError(t, err, tc.status, tc.code, tc.class)
			if len(chunks) != 1 {
				t.Errorf("delivered %d chunks, want the one before the failure", len(chunks))
			}
		})
	}
}

func TestDecodeStreamStopsWhenTheReaderIsGone(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := DecodeStream(ctx, "Test", strings.NewReader(helloChunk), "test/model", make(chan modality.ChatChunk))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context canceled", err)
	}
}

// toolCallStream puts each fragment into an event of its own.
func toolCallStream(fragments []string) string {
	var body strings.Builder
	for _, fragment := range fragments {
		fmt.Fprintf(&body, "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[%s]}}]}\n\n", fragment)
	}
	return body.String() + finishChunk + doneMarker
}

// Fragments are written as {index?, id?, name?, arguments}; providers disagree
// about which members identify the call a fragment continues.
func TestDecodeStreamCorrelatesToolCallFragments(t *testing.T) {
	t.Parallel()

	for name, fragments := range map[string][]string{
		"openai": {
			`{"index":0,"id":"a","function":{"name":"one","arguments":""}}`,
			`{"index":1,"id":"b","function":{"name":"two","arguments":""}}`,
			`{"index":1,"function":{"arguments":"{\"n\":2}"}}`,
			`{"index":0,"function":{"arguments":"{\"n\":1}"}}`,
		},
		"index omitted": {
			`{"id":"a","function":{"name":"one","arguments":"{\"n\":"}}`,
			`{"function":{"arguments":"1}"}}`,
			`{"id":"b","function":{"name":"two","arguments":"{\"n\":"}}`,
			`{"function":{"arguments":"2}"}}`,
		},
		"every call at index zero": {
			`{"index":0,"id":"a","function":{"name":"one","arguments":"{\"n\":1}"}}`,
			`{"index":0,"id":"b","function":{"name":"two","arguments":"{\"n\":"}}`,
			`{"index":0,"function":{"arguments":"2}"}}`,
		},
		"id and name repeated": {
			`{"index":0,"id":"a","function":{"name":"one","arguments":"{\"n\":"}}`,
			`{"index":0,"id":"a","function":{"name":"one","arguments":"1}"}}`,
			`{"index":1,"id":"b","function":{"name":"two","arguments":"{\"n\":2}"}}`,
		},
		"only the name repeated": {
			`{"index":0,"id":"a","function":{"name":"one","arguments":"{\"n\":"}}`,
			`{"index":0,"function":{"name":"one","arguments":"1}"}}`,
			`{"index":1,"id":"b","function":{"name":"two","arguments":"{\"n\":2}"}}`,
		},
		"another id with the name": {
			`{"index":0,"id":"a","function":{"arguments":""}}`,
			`{"index":0,"id":"zz","function":{"name":"one","arguments":"{\"n\":1}"}}`,
			`{"index":1,"id":"b","function":{"name":"two","arguments":"{\"n\":2}"}}`,
		},
		"id regenerated per fragment": {
			`{"index":0,"id":"a","function":{"name":"one","arguments":"{\"n\":"}}`,
			`{"index":0,"id":"zz","function":{"arguments":"1}"}}`,
			`{"index":1,"id":"b","function":{"name":"two","arguments":"{\"n\":2}"}}`,
		},
		"name after the id": {
			`{"index":0,"id":"a","function":{"name":"","arguments":""}}`,
			`{"index":0,"function":{"name":"one","arguments":"{\"n\":"}}`,
			`{"index":0,"function":{"arguments":"1}"}}`,
			`{"index":1,"id":"b","function":{"arguments":"{\"n\":"}}`,
			`{"index":1,"function":{"name":"two","arguments":"2}"}}`,
		},
		"indexes that do not start at zero": {
			`{"index":1,"id":"a","function":{"name":"one","arguments":"{\"n\":1}"}}`,
			`{"index":2,"id":"b","function":{"name":"two","arguments":"{\"n\":2}"}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			chunks, err := decode(toolCallStream(fragments))
			if err != nil {
				t.Fatal(err)
			}
			type call struct{ id, name, arguments string }
			calls := map[int]*call{}
			for _, chunk := range chunks {
				for _, fragment := range chunk.Choices[0].Delta.ToolCalls {
					if calls[fragment.Index] == nil {
						calls[fragment.Index] = &call{id: fragment.ID, name: fragment.Function.Name}
					} else if fragment.ID != "" || fragment.Type != "" || fragment.Function.Name != "" {
						t.Errorf("continuation fragment repeats the call identity: %#v", fragment)
					}
					calls[fragment.Index].arguments += fragment.Function.Arguments
				}
			}
			if len(calls) != 2 || *calls[0] != (call{"a", "one", `{"n":1}`}) || *calls[1] != (call{"b", "two", `{"n":2}`}) {
				t.Errorf("calls = %+v %+v", calls[0], calls[1])
			}
		})
	}
}

func TestDecodeStreamRefusesUnnamedToolCall(t *testing.T) {
	t.Parallel()

	chunks, err := decode(toolCallStream([]string{`{"index":0,"id":"a","function":{"arguments":"{}"}}`}))
	wantError(t, err, http.StatusBadGateway, "provider_invalid_response", apierror.ClassTransient)
	for _, chunk := range chunks {
		if len(chunk.Choices[0].Delta.ToolCalls) > 0 || chunk.Choices[0].FinishReason != nil {
			t.Errorf("delivered %#v before refusing the call", chunk)
		}
	}
}

func TestStreamDeliversChunksAndAttributesTruncationOnce(t *testing.T) {
	t.Parallel()

	ctx, gate := executiontest.Record(context.Background())
	adapter := NewChatAdapter(newTestClient(t, reply("text/event-stream", helloChunk)), "test/test-model")
	stream, err := adapter.Stream(ctx, userMessage("hello"))
	if err != nil {
		t.Fatal(err)
	}
	var chunks []modality.ChatChunk
	for chunk := range stream {
		chunks = append(chunks, chunk)
	}
	if len(chunks) != 2 || chunks[0].Err != nil || chunks[0].Choices[0].Delta.Content != "hello" || chunks[0].Model != "test/test-model" {
		t.Fatalf("chunks = %#v, want the content and then an error", chunks)
	}
	wantError(t, chunks[1].Err, http.StatusBadGateway, "provider_incomplete_stream", apierror.ClassTransient)
	wantOnlyFailure(t, gate, "provider_incomplete_stream")
}
