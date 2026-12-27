package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const testModel = "anthropic/claude-sonnet-4-6"

func newTestAdapter(t *testing.T, handler http.HandlerFunc) *ChatAdapter {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewChatAdapter(NewClient(config.ProviderConfig{
		APIKey: "sk-anthropic", BaseURL: server.URL, Timeout: time.Second, Retry: config.RetryConfig{MaxAttempts: 1},
	}), testModel, 4096)
}

func userRequest(text string) *modality.ChatRequest {
	return &modality.ChatRequest{
		Model:    testModel,
		Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewTextContent(text)}},
	}
}

func requireAPIError(t *testing.T, err error, code string) apierror.APIError {
	t.Helper()
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != code {
		t.Fatalf("error = %#v, want code %s", err, code)
	}
	return *apiErr
}

func TestCompleteTranslatesRequestAndResponse(t *testing.T) {
	t.Parallel()

	adapter := newTestAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "sk-anthropic" || r.Header.Get("anthropic-version") != "2023-06-01" {
			t.Errorf("unexpected request %s %v", r.URL.Path, r.Header)
		}
		if beta := r.Header.Values("anthropic-beta"); len(beta) != 0 {
			t.Errorf("anthropic-beta = %v, want none for a plain request", beta)
		}
		body, _ := io.ReadAll(r.Body)
		assertJSON(t, body, `{"model":"claude-sonnet-4-6","max_tokens":4096,"system":"Be brief.","messages":[{"role":"user","content":[{"type":"text","text":"Hello"}]}]}`)
		_, _ = w.Write([]byte(`{
			"id":"msg_1","model":"claude-sonnet-4-6","stop_reason":"tool_use",
			"content":[
				{"type":"thinking","thinking":"hm","signature":"s"},
				{"type":"text","text":"Look"},
				{"type":"text","text":"ing","citations":[{"type":"page_location","cited_text":"x","document_title":"Report","start_page_number":2,"end_page_number":3}]},
				{"type":"server_tool_use","id":"srv","name":"web_search","input":{}},
				{"type":"tool_use","id":"call_1","name":"now","input":{}}
			],
			"usage":{"input_tokens":12,"output_tokens":7,"cache_read_input_tokens":3,"cache_creation_input_tokens":2,"output_tokens_details":{"thinking_tokens":4}}
		}`))
	})

	request := userRequest("Hello")
	request.Messages = append([]modality.ChatMessage{{Role: "system", Content: modality.NewTextContent("Be brief.")}}, request.Messages...)
	response, err := adapter.Complete(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	choice := response.Choices[0]
	if response.ID != "msg_1" || response.Model != testModel || *choice.Message.Content.Text != "Looking" || choice.FinishReason != "tool_calls" {
		t.Fatalf("response = %+v", response)
	}
	if calls := choice.Message.ToolCalls; len(calls) != 1 || calls[0].ID != "call_1" || calls[0].Function.Arguments != "{}" {
		t.Fatalf("tool calls = %+v, want only the client's call", calls)
	}
	if sources := choice.Citations; len(sources) != 1 || sources[0].Title != "Report" {
		t.Errorf("citations = %+v", sources)
	}
	want := modality.Usage{PromptTokens: 17, CompletionTokens: 7, TotalTokens: 24, CachedInputTokens: 3, CacheWrite5mTokens: 2, ReasoningTokens: 4}
	if response.Usage != want {
		t.Fatalf("usage = %+v, want %+v", response.Usage, want)
	}
}

func TestCompleteRejectsMalformedResponses(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"empty object":     `{}`,
		"no ID":            `{"stop_reason":"end_turn","content":[]}`,
		"no stop reason":   `{"id":"msg_1","content":[]}`,
		"negative usage":   `{"id":"msg_1","stop_reason":"end_turn","usage":{"output_tokens":-1}}`,
		"unnamed tool use": `{"id":"msg_1","stop_reason":"tool_use","content":[{"type":"tool_use","id":"a"}]}`,
		"no ID of the use": `{"id":"msg_1","stop_reason":"tool_use","content":[{"type":"tool_use","name":"f"}]}`,
		"not JSON":         `<html>`,
	} {
		t.Run(name, func(t *testing.T) {
			adapter := newTestAdapter(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
			_, err := adapter.Complete(context.Background(), userRequest("Hello"))
			apiErr := requireAPIError(t, err, "provider_invalid_response")
			if !apiErr.Class().Failover() {
				t.Errorf("a malformed response must allow failover: %v", apiErr)
			}
		})
	}
}

func TestCompleteAcceptsAnAnswerWithoutContent(t *testing.T) {
	t.Parallel()

	adapter := newTestAdapter(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":"msg_1","content":[],"stop_reason":"refusal","usage":{"input_tokens":1}}`)
	})
	response, err := adapter.Complete(context.Background(), userRequest("Hello"))
	if err != nil || response.Choices[0].FinishReason != "content_filter" {
		t.Fatalf("response = %+v, error = %v", response, err)
	}
}

func TestProviderErrorsKeepTheirClass(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		status      int
		body        string
		code        string
		class       apierror.Class
		wantMessage string
	}{
		"bad key":        {401, `{"error":{"type":"authentication_error","message":"invalid x-api-key"}}`, "provider_auth_failed", apierror.ClassAccount, ""},
		"unknown model":  {404, `{"error":{"type":"not_found_error","message":"model: nope"}}`, "provider_model_unavailable", apierror.ClassAccount, ""},
		"rate limited":   {429, `{"error":{"type":"rate_limit_error","message":"slow down"}}`, "", apierror.ClassTransient, ""},
		"overloaded":     {529, `{"error":{"type":"overloaded_error","message":"Overloaded"}}`, "", apierror.ClassTransient, ""},
		"invalid prompt": {400, `{"error":{"type":"invalid_request_error","message":"prompt is too long"}}`, "", apierror.ClassFinal, "prompt is too long"},
	} {
		t.Run(name, func(t *testing.T) {
			adapter := newTestAdapter(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			_, err := adapter.Complete(context.Background(), userRequest("Hello"))
			apiErr := apierror.From(err)
			if apiErr.Class() != tc.class || tc.code != "" && apiErr.Code != tc.code || tc.wantMessage != "" && apiErr.Message != tc.wantMessage {
				t.Fatalf("error = %+v (class %v), want code %q class %v", apiErr, apiErr.Class(), tc.code, tc.class)
			}
		})
	}
}

func TestCountTokensUsesTheNativeEndpoint(t *testing.T) {
	t.Parallel()

	adapter := newTestAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/count_tokens" || r.Header.Get("anthropic-beta") != filesBeta {
			t.Errorf("unexpected request %s, betas %q", r.URL.Path, r.Header.Get("anthropic-beta"))
		}
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["max_tokens"] != nil || payload["messages"] == nil {
			t.Errorf("payload = %v, error = %v", payload, err)
		}
		_, _ = io.WriteString(w, `{"input_tokens":42}`)
	})
	request := &modality.ChatRequest{Model: testModel, Messages: []modality.ChatMessage{{
		Role: "user", Content: modality.NewPartContent(modality.ContentPart{Type: "file", File: &modality.FilePart{FileID: "file_1"}}),
	}}}
	result, err := adapter.CountTokens(context.Background(), request)
	if err != nil || result.InputTokens != 42 || result.Source != modality.TokenCountSourceProviderReported {
		t.Fatalf("result = %+v, error = %v", result, err)
	}

	for _, answer := range []string{`{}`, `{"input_tokens":-1}`} {
		adapter := newTestAdapter(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) })
		_, err := adapter.CountTokens(context.Background(), userRequest("Hello"))
		requireAPIError(t, err, "provider_invalid_response")
	}
}

func assertJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	normalize := func(data []byte) string {
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			t.Fatalf("invalid JSON %s: %v", data, err)
		}
		normalized, _ := json.Marshal(value)
		return string(normalized)
	}
	if got, want := normalize(got), normalize([]byte(want)); got != want {
		t.Errorf("JSON mismatch\n got %s\nwant %s", got, want)
	}
}
