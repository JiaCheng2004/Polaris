package bedrock

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/aws/awstest"
)

func TestStream(t *testing.T) {
	client := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/model/amazon.nova-2-lite-v1:0/converse-stream" || r.Header.Get("Accept") != "application/vnd.amazon.eventstream" {
			t.Errorf("request = %s %v", r.URL.Path, r.Header)
		}
		for _, event := range [][2]string{
			{"messageStart", `{"role":"assistant"}`},
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hello"}}`},
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"\n\n"}}`},
			{"contentBlockStop", `{"contentBlockIndex":0}`},
			{"contentBlockStart", `{"contentBlockIndex":1,"start":{"toolUse":{"toolUseId":"a","name":"lookup"}}}`},
			{"contentBlockDelta", `{"contentBlockIndex":1,"delta":{"toolUse":{"input":"{\"city\":"}}}`},
			{"contentBlockDelta", `{"contentBlockIndex":1,"delta":{"toolUse":{"input":"\"SF\"}"}}}`},
			{"contentBlockStart", `{"contentBlockIndex":2,"start":{"toolUse":{"toolUseId":"b","name":"now"}}}`},
			{"messageStop", `{"stopReason":"tool_use"}`},
			{"metadata", `{"usage":{"inputTokens":5,"outputTokens":2,"totalTokens":7},"metrics":{"latencyMs":1}}`},
		} {
			_, _ = w.Write(awstest.Event(event[0], event[1]))
		}
	})
	stream, err := NewChatAdapter(client, testModel, nil).Stream(context.Background(), &modality.ChatRequest{Model: testModel})
	if err != nil {
		t.Fatal(err)
	}
	var text, finish string
	var usage modality.Usage
	calls := map[int]modality.ToolCall{}
	ids := map[string]bool{}
	for chunk := range stream {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		ids[chunk.ID] = true
		if chunk.Usage != nil {
			usage = *chunk.Usage
		}
		for _, choice := range chunk.Choices {
			text += choice.Delta.Content
			for _, fragment := range choice.Delta.ToolCalls {
				call := calls[fragment.Index]
				call.ID += fragment.ID
				call.Function.Name += fragment.Function.Name
				call.Function.Arguments += fragment.Function.Arguments
				calls[fragment.Index] = call
			}
			if choice.FinishReason != nil {
				finish = *choice.FinishReason
			}
		}
	}
	if text != "Hello\n\n" || finish != "tool_calls" || usage.TotalTokens != 7 || len(ids) != 1 {
		t.Errorf("text %q, finish reason %q, usage %+v, IDs %v", text, finish, usage, ids)
	}
	if first, second := calls[0], calls[1]; first.ID != "a" || first.Function.Name != "lookup" || first.Function.Arguments != `{"city":"SF"}` ||
		second.ID != "b" || second.Function.Name != "now" || second.Function.Arguments != "" {
		t.Errorf("tool calls = %+v", calls)
	}
}

func TestDecodeStreamEndsOnlyWithMessageStop(t *testing.T) {
	start := awstest.Event("messageStart", `{"role":"assistant"}`)
	stop := awstest.Event("messageStop", `{"stopReason":"end_turn"}`)
	decode := func(frames ...[]byte) (int, error) {
		dst := make(chan modality.ChatChunk, 8)
		err := decodeStream(context.Background(), bytes.NewReader(bytes.Join(frames, nil)), testModel, dst)
		return len(dst), err
	}
	if chunks, err := decode(start, stop); err != nil || chunks != 2 {
		t.Errorf("complete stream: %d chunks, %v", chunks, err)
	}
	_, err := decode(start)
	wantError(t, err, http.StatusBadGateway, "provider_incomplete_stream")
	if _, err := decode(start, stop[:5]); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("stream cut inside a frame: error = %v, want io.ErrUnexpectedEOF", err)
	}
	_, err = decode(start, awstest.Event("contentBlockDelta", `{`))
	wantError(t, err, http.StatusBadGateway, "provider_stream_error")
	_, err = decode(start, stop, awstest.Event("metadata", `{"usage":{"inputTokens":-1}}`))
	wantError(t, err, http.StatusBadGateway, "provider_invalid_response")
}

func TestDecodeStreamMapsExceptions(t *testing.T) {
	for name, want := range map[string]struct {
		status int
		code   string
	}{
		"throttlingException":         {http.StatusTooManyRequests, "provider_rate_limit"},
		"serviceUnavailableException": {http.StatusBadGateway, "provider_server_error"},
		"internalServerException":     {http.StatusBadGateway, "provider_server_error"},
		"modelStreamErrorException":   {http.StatusBadGateway, "provider_server_error"},
		"validationException":         {http.StatusBadRequest, "provider_bad_request"},
	} {
		err := decodeStream(context.Background(), bytes.NewReader(awstest.Exception(name, `{"message":"no"}`)), testModel, make(chan modality.ChatChunk, 1))
		t.Run(name, func(t *testing.T) { wantError(t, err, want.status, want.code) })
	}
}
