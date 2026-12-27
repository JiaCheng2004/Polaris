package openaicompat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func complete(t *testing.T, body string) (*modality.ChatResponse, error) {
	t.Helper()
	return completeIn(context.Background(), t, body)
}

func completeIn(ctx context.Context, t *testing.T, body string) (*modality.ChatResponse, error) {
	t.Helper()
	adapter := NewChatAdapter(newTestClient(t, reply("application/json", body)), "test/test-model")
	return adapter.Complete(ctx, userMessage("hello"))
}

func TestCompleteTranslatesBothWays(t *testing.T) {
	t.Parallel()

	var path, authorization, body string
	adapter := NewChatAdapter(newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path, authorization = r.URL.Path, r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		_, _ = w.Write([]byte(`{"id":"c1","created":7,"model":"test-model-0613","choices":[
			{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))
	}), "test/test-model")

	response, err := adapter.Complete(context.Background(), userMessage("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if path != "/chat/completions" || authorization != "Bearer sk-test" {
		t.Errorf("request went to %s with authorization %q", path, authorization)
	}
	if want := `{"model":"test-model","messages":[{"role":"user","content":"hello"}]}`; body != want {
		t.Errorf("request body = %s, want %s", body, want)
	}
	got, _ := json.Marshal(response)
	want := `{"id":"c1","object":"chat.completion","created":7,"model":"test/test-model",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	if string(got) != want {
		t.Errorf("response = %s\nwant       %s", got, want)
	}
}

func TestCompleteAcceptsProviderVariants(t *testing.T) {
	t.Parallel()

	const usage = `,"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}`
	message := func(message string) string {
		return `{"id":"c","choices":[{"index":0,"message":` + message + `,"finish_reason":"stop"}]` + usage + `}`
	}
	for name, tc := range map[string]struct {
		body  string
		check func(modality.ChatResponse) bool
	}{
		"no response id": {
			`{"choices":[{"index":0,"message":{"content":"x"},"finish_reason":"stop"}]}`,
			func(r modality.ChatResponse) bool { return r.ID == "" && r.Created > 0 },
		},
		"content as parts, with reasoning": {
			message(`{"content":[{"type":"thinking","thinking":[{"type":"text","text":"hm"}]},{"type":"text","text":"a"},{"type":"text","text":"b"}]}`),
			func(r modality.ChatResponse) bool { return *r.Choices[0].Message.Content.Text == "ab" },
		},
		"refusal": {
			message(`{"content":null,"refusal":"no"}`),
			func(r modality.ChatResponse) bool {
				return r.Choices[0].Message.Refusal == "no" && r.Choices[0].Message.Content.Text == nil
			},
		},
		"tool call without id or type": {
			message(`{"content":null,"tool_calls":[{"function":{"name":"f","arguments":"{}"}}]}`),
			func(r modality.ChatResponse) bool {
				call := r.Choices[0].Message.ToolCalls[0]
				return strings.HasPrefix(call.ID, "call_") && call.Type == "function"
			},
		},
		"tokens written to the cache": {
			`{"choices":[{"message":{"content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":3,"cache_write_tokens":6}}}`,
			func(r modality.ChatResponse) bool {
				return r.Usage.PromptTokens == 10 && r.Usage.CachedInputTokens == 3 && r.Usage.CacheWrite5mTokens == 6
			},
		},
		"cached tokens outside the details": {
			`{"choices":[{"message":{"content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"cached_tokens":4}}`,
			func(r modality.ChatResponse) bool { return r.Usage.CachedInputTokens == 4 },
		},
		"cached tokens in both places": {
			`{"choices":[{"message":{"content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"cached_tokens":4,"prompt_tokens_details":{"cached_tokens":4}}}`,
			func(r modality.ChatResponse) bool { return r.Usage.CachedInputTokens == 4 },
		},
		"reasoning counted only in the total": {
			`{"choices":[{"message":{"content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":35,"completion_tokens_details":{"reasoning_tokens":20}}}`,
			func(r modality.ChatResponse) bool {
				return r.Usage.CompletionTokens == 25 && r.Usage.ReasoningTokens == 20 && r.Usage.TotalTokens == 35
			},
		},
		"reasoning counted in the completion": {
			`{"choices":[{"message":{"content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":25,"total_tokens":35,"completion_tokens_details":{"reasoning_tokens":20}}}`,
			func(r modality.ChatResponse) bool {
				return r.Usage.CompletionTokens == 25 && r.Usage.ReasoningTokens == 20
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response, err := complete(t, tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.check(*response) {
				got, _ := json.Marshal(response)
				t.Fatalf("response = %s", got)
			}
		})
	}
}

func TestCompleteTranslatesFinishReasons(t *testing.T) {
	t.Parallel()

	for reason, want := range map[string]string{
		"stop": "stop", "eos": "stop", "end_turn": "stop",
		"length": "length", "model_length": "length",
		"tool_calls": "tool_calls", "function_call": "tool_calls",
		"content_filter": "content_filter", "something_new": "something_new",
	} {
		response, err := complete(t, `{"choices":[{"message":{"content":"x"},"finish_reason":"`+reason+`"}]}`)
		if err != nil {
			t.Errorf("%s: %v", reason, err)
		} else if got := response.Choices[0].FinishReason; got != want {
			t.Errorf("%s: finish reason = %q, want %q", reason, got, want)
		}
	}
}

func TestCompleteRefusesInvalidResponses(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"no choices":             `{"id":"c","choices":[]}`,
		"no finish reason":       `{"choices":[{"message":{"content":"x"}}]}`,
		"negative choice index":  `{"choices":[{"index":-1,"message":{"content":"x"},"finish_reason":"stop"}]}`,
		"duplicate choice index": `{"choices":[{"message":{"content":"x"},"finish_reason":"stop"},{"message":{"content":"y"},"finish_reason":"stop"}]}`,
		"negative usage":         `{"choices":[{"message":{"content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":-1}}`,
		"unnamed tool call":      `{"choices":[{"message":{"tool_calls":[{"id":"a","function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		"not JSON":               `<html>`,
		"wrong content type":     `{"choices":[{"message":{"content":7},"finish_reason":"stop"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := complete(t, body)
			wantError(t, err, http.StatusBadGateway, "provider_invalid_response", apierror.ClassTransient)
		})
	}
}

func TestCompleteReportsErrorsSentWithSuccess(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		body   string
		status int
		code   string
		class  apierror.Class
	}{
		"error object": {
			`{"error":{"message":"slow down","code":429}}`,
			http.StatusTooManyRequests, "provider_rate_limit", apierror.ClassTransient,
		},
		"error text": {
			`{"error":"overloaded"}`,
			http.StatusBadGateway, "provider_stream_error", apierror.ClassTransient,
		},
		"failed choice": {
			`{"choices":[{"message":{"content":""},"finish_reason":"error","error":{"message":"upstream died","code":502}}]}`,
			http.StatusBadGateway, "provider_server_error", apierror.ClassTransient,
		},
		"finish reason error": {
			`{"choices":[{"message":{"content":"par"},"finish_reason":"error"}]}`,
			http.StatusBadGateway, "provider_stream_error", apierror.ClassTransient,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := complete(t, tc.body)
			wantError(t, err, tc.status, tc.code, tc.class)
		})
	}
}

// A response that decodes but cannot be used is the provider's failure, and must
// reach its health record exactly once.
func TestCompleteAttributesAnInvalidResponseOnce(t *testing.T) {
	t.Parallel()

	ctx, gate := executiontest.Record(context.Background())
	if _, err := completeIn(ctx, t, `{"id":"c","choices":[]}`); err == nil {
		t.Fatal("Complete() succeeded")
	}
	wantOnlyFailure(t, gate, "provider_invalid_response")
}

// wantOnlyFailure checks that the provider was contacted once, answered, and
// failed with the given error.
func wantOnlyFailure(t *testing.T, gate *executiontest.Gate, code string) {
	t.Helper()
	outcome := gate.Only(t)
	wantError(t, outcome.Err, http.StatusBadGateway, code, apierror.ClassTransient)
	if outcome.Status != http.StatusOK || outcome.Local || outcome.Unreachable {
		t.Fatalf("outcome = %+v, want a failure of a provider that answered", outcome)
	}
}
