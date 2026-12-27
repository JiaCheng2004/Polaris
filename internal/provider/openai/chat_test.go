package openai

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func chatRequest(t *testing.T, document string) *modality.ChatRequest {
	t.Helper()
	request := &modality.ChatRequest{Model: "openai/gpt-5.4-mini"}
	if err := json.Unmarshal([]byte(document), request); err != nil {
		t.Fatal(err)
	}
	return request
}

func TestChatUsesWhatCurrentModelsTake(t *testing.T) {
	t.Parallel()

	client, request := newRecordingClient(t, reply(http.StatusOK, "application/json",
		`{"id":"c","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	adapter := NewChatAdapter(client, "openai/gpt-5.4-mini")
	response, err := adapter.Complete(t.Context(), chatRequest(t, `{"max_tokens":32,"reasoning":{"effort":"minimal"},"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if response.Model != "openai/gpt-5.4-mini" {
		t.Errorf("model = %q", response.Model)
	}
	if request.path != "/v1/chat/completions" || request.authorization != "Bearer sk-test" {
		t.Errorf("request = %#v", request)
	}
	if want := `{"model":"gpt-5.4-mini","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":32,"reasoning_effort":"low"}`; string(request.body) != want {
		t.Errorf("body = %s, want %s", request.body, want)
	}
}

func TestChatMapsAnExhaustedQuota(t *testing.T) {
	t.Parallel()

	client, _ := newRecordingClient(t, reply(http.StatusTooManyRequests, "application/json",
		`{"error":{"message":"You exceeded your current quota.","type":"insufficient_quota","code":"insufficient_quota"}}`))
	_, err := NewChatAdapter(client, testModel).Complete(t.Context(), chatRequest(t, `{"messages":[]}`))
	wantCode(t, err, http.StatusTooManyRequests, "quota_exceeded")
}

func TestNativeResponsesAreNotStored(t *testing.T) {
	t.Parallel()

	client, request := newRecordingClient(t, reply(http.StatusOK, "application/json",
		`{"id":"r","object":"response","status":"completed","model":"gpt-6.2-sol","output":[]}`))
	response, err := NewChatAdapter(client, testModel).CreateResponse(t.Context(), json.RawMessage(`{"model":"alias","input":"hi"}`), testModel)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"input":"hi","model":"gpt-6.2-sol","store":false}`; string(request.body) != want {
		t.Errorf("body = %s, want %s", request.body, want)
	}
	if want := `{"id":"r","model":"openai/gpt-6.2-sol","object":"response","output":[],"status":"completed"}`; string(response.Payload) != want {
		t.Errorf("payload = %s, want %s", response.Payload, want)
	}
}

func TestUnusableNativeResponses(t *testing.T) {
	t.Parallel()

	for name, document := range map[string]string{
		"no ID":             `{"id":" ","object":"response","status":"completed","output":[]}`,
		"another object":    `{"id":"r","object":"chat.completion","status":"completed","output":[]}`,
		"no output":         `{"id":"r","object":"response","status":"completed"}`,
		"an unknown status": `{"id":"r","object":"response","status":"done","output":[]}`,
		"an odd output":     `{"id":"r","object":"response","status":"completed","output":{}}`,
	} {
		client, _ := newRecordingClient(t, reply(http.StatusOK, "application/json", document))
		response, err := NewChatAdapter(client, testModel).CreateResponse(t.Context(), json.RawMessage(`{"input":"hi"}`), testModel)
		if err == nil {
			t.Fatalf("%s: accepted as %s", name, response.Payload)
		}
		wantCode(t, err, http.StatusBadGateway, "provider_invalid_response")
	}
}

func TestNativeResponsesReportUsage(t *testing.T) {
	t.Parallel()

	respond := func(usage string) (*modality.Usage, *modality.Usage, error) {
		const document = `{"id":"r","object":"response","status":"completed","output":[],"usage":`
		client, _ := newRecordingClient(t, reply(http.StatusOK, "application/json", document+usage+`}`))
		response, err := NewChatAdapter(client, testModel).CreateResponse(t.Context(), json.RawMessage(`{"input":"hi"}`), testModel)
		if err != nil {
			return nil, nil, err
		}
		client, _ = newRecordingClient(t, reply(http.StatusOK, "text/event-stream", event(`{"type":"response.completed","response":`+document+usage+`}}`)))
		stream, err := NewChatAdapter(client, testModel).StreamResponse(t.Context(), json.RawMessage(`{"input":"hi","stream":true}`), testModel)
		if err != nil {
			return nil, nil, err
		}
		last := <-stream
		return response.Usage, last.Usage, last.Err
	}

	want := modality.Usage{
		PromptTokens: 12000, CompletionTokens: 50, TotalTokens: 12050, CachedInputTokens: 4000, CacheWrite5mTokens: 3000, CacheWrite1hTokens: 4000,
		ReasoningTokens: 30, Source: modality.TokenCountSourceProviderReported,
	}
	complete, streamed, err := respond(usage)
	if err != nil || complete == nil || *complete != want || streamed == nil || *streamed != want {
		t.Errorf("usage = %#v and %#v, error = %v, want %#v", complete, streamed, err, want)
	}
	if complete, streamed, err = respond(`null`); err != nil || complete != nil || streamed != nil {
		t.Errorf("usage = %#v and %#v, error = %v, want none", complete, streamed, err)
	}
	_, _, err = respond(`{"input_tokens":-1}`)
	wantCode(t, err, http.StatusBadGateway, "provider_invalid_response")
}
