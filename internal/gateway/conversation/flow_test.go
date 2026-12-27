package conversation

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const (
	chatPath         = "/v1/chat/completions"
	responsesPath    = "/v1/responses"
	messagesPath     = "/v1/messages"
	interactionsPath = "/v1/interactions"
)

// ask returns a request for a model in each format. The members are added to it.
func ask(path, model, members string) string {
	if members != "" {
		members = "," + members
	}
	switch path {
	case chatPath:
		return `{"model":"` + model + `","messages":[{"role":"user","content":"ping"}]` + members + `}`
	case responsesPath:
		return `{"model":"` + model + `","input":"ping"` + members + `}`
	case messagesPath:
		return `{"model":"` + model + `","max_tokens":50,"messages":[{"role":"user","content":"ping"}]` + members + `}`
	default:
		return `{"protocol_version":"v1","model":"` + model + `","input":[{"id":"i1","type":"message","message":{"role":"user","content":[{"type":"input_text","text":"ping"}]}}],"output":{"modalities":["text"]}` + members + `}`
	}
}

// A service may forward the X-Request-ID that it was called with itself. All requests of
// this test have the same one.
func TestAnswersHaveIDsOfTheirOwn(t *testing.T) {
	const anonymous = `{"choices":[{"index":0,"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}],"usage":` + completionUsage + `}`
	for path, prefixes := range map[string][]string{
		chatPath: {"chatcmpl-req-"}, responsesPath: {"resp_req-", "msg_req-"}, messagesPath: {"msg_req-"}, interactionsPath: {"int_req-", "item_req-"},
	} {
		g := newGateway(t, nil)
		seen := map[any]bool{}
		for range 2 {
			g.xai.answers(sends(anonymous))
			answer := document(t, g.post(path, ask(path, grok, "")), http.StatusOK)
			ids := []any{answer["id"]}
			if len(prefixes) > 1 {
				ids = append(ids, at(answer, "output", 0, "id"))
			}
			for i, id := range ids {
				if text, _ := id.(string); !strings.HasPrefix(text, prefixes[i]) || seen[id] {
					t.Errorf("%s: the ID %q is not new or does not begin with %q", path, id, prefixes[i])
				}
				seen[id] = true
			}
			if issued, stated := answer["provider_request_id"]; stated {
				t.Errorf("%s: the provider gave no ID, not %q", path, issued)
			}
		}
	}

	g := newGateway(t, nil)
	g.xai.answers(completion("pong"))
	if answer := document(t, g.post(interactionsPath, ask(interactionsPath, grok, "")), http.StatusOK); answer["provider_request_id"] != "up_1" {
		t.Errorf("the ID of the provider is missing in %v", answer)
	}
}

func TestEveryFormatIsAnswered(t *testing.T) {
	answerText := map[string][]any{
		chatPath:         {"choices", 0, "message", "content"},
		responsesPath:    {"output", 0, "content", 0, "text"},
		messagesPath:     {"content", 0, "text"},
		interactionsPath: {"output", 0, "message", "content", 0, "text"},
	}
	format := map[string]string{chatPath: "chat_completions", responsesPath: "responses", messagesPath: "messages", interactionsPath: "interactions"}
	for path, text := range answerText {
		t.Run(format[path], func(t *testing.T) {
			g := newGateway(t, nil)
			g.xai.answers(completion("pong"))
			response := g.post(path, ask(path, grok, ""))
			body := document(t, response, http.StatusOK)
			if got := at(body, text...); got != "pong" {
				t.Errorf("answer = %v in %s", got, response.Body)
			}
			if model := body["model"]; path != interactionsPath && model != xaiModel {
				t.Errorf("model = %v", model)
			}
			for name, want := range map[string]string{
				"Content-Type": "application/json; charset=utf-8", "X-Polaris-Resolved-Model": xaiModel, "X-Polaris-Resolved-Provider": "xai",
				"X-Polaris-Routing-Mode": "alias", "X-Polaris-Fallback": "", "X-Polaris-Cache": "bypass",
			} {
				if got := response.Header().Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			sent := g.xai.last(t)
			if sent.path != "/chat/completions" || sent.body["model"] != "grok-test" || at(sent.body, "messages", 0, "role") != "user" || sent.body["routing"] != nil {
				t.Errorf("xAI got %s at %s", sent.raw, sent.path)
			}

			outcome := g.reported()
			outcome.ProviderLatencyMs, outcome.TotalLatencyMs = 0, 0
			want := outcome
			want.Model, want.Provider, want.Modality, want.InterfaceFamily = xaiModel, "xai", modality.ModalityChat, format[path]
			want.StatusCode, want.FinishReasons, want.ErrorType = 200, []string{"stop"}, ""
			want.PromptTokens, want.CompletionTokens, want.TotalTokens, want.CachedInputTokens, want.ReasoningTokens = 9, 3, 12, 4, 1
			want.TokenSource, want.UsageComplete = modality.TokenCountSourceProviderReported, true
			if !reflect.DeepEqual(outcome, want) {
				t.Errorf("outcome = %+v\nwant %+v", outcome, want)
			}
			if len(g.errors) != 0 {
				t.Errorf("errors = %v", g.errors)
			}
		})
	}
}

func TestEveryFormatIsStreamed(t *testing.T) {
	for path, want := range map[string]string{
		chatPath:         "[DONE]",
		responsesPath:    "response.completed",
		messagesPath:     "message_stop",
		interactionsPath: "interaction.completed",
	} {
		t.Run(path, func(t *testing.T) {
			g := newGateway(t, nil)
			g.xai.answers(completionStream("po", "ng"))
			body, headers := ask(path, grok, `"stream":true`), []string(nil)
			if path == interactionsPath {
				body, headers = ask(path, grok, ""), []string{"Accept", "text/event-stream"}
			}
			response := g.post(path, body, headers...)
			if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/event-stream; charset=utf-8" || response.Header().Get("X-Polaris-Resolved-Model") != xaiModel {
				t.Fatalf("status = %d, headers = %v", response.Code, response.Header())
			}
			events := parseEvents(t, response.Body.String())
			last := events[len(events)-1]
			if last.name != want && last.raw != want {
				t.Errorf("the last event is %+v", last)
			}
			if got := response.Body.String(); !strings.Contains(got, `"po"`) || !strings.Contains(got, `"ng"`) {
				t.Errorf("the pieces were not relayed: %s", got)
			}
			if sent := g.xai.last(t); sent.body["stream"] != true || at(sent.body, "stream_options", "include_usage") != true {
				t.Errorf("xAI got %s", sent.raw)
			}
			outcome := g.reported()
			if outcome.StatusCode != 200 || outcome.PromptTokens != 9 || !outcome.UsageComplete || !reflect.DeepEqual(outcome.FinishReasons, []string{"stop"}) || outcome.ErrorType != "" {
				t.Errorf("outcome = %+v", outcome)
			}
		})
	}
}

// A provider that speaks the format of a request gets it as it is, and so does the
// caller its answer.
func TestNativeFormats(t *testing.T) {
	const thinking = `"thinking":{"type":"adaptive","display":"omitted"}`
	for name, test := range map[string]struct {
		path, model, members string
		upstream             func(*gateway) *upstream
		script               http.HandlerFunc
		wantPath             string
		answer               string
		usage                [2]int
	}{
		"responses": {
			path: responsesPath, model: assistant, members: `"routing":{"cost_tier":"low"},"reasoning":{"summary":"auto"}`,
			upstream: func(g *gateway) *upstream { return g.openai }, script: sends(openaiResponseDocument("completed", "pong")),
			wantPath: "/responses", answer: "resp_up", usage: [2]int{9, 3},
		},
		"messages": {
			path: messagesPath, model: claude, members: thinking,
			upstream: func(g *gateway) *upstream { return g.anthropic }, script: anthropicMessageOf("pong"),
			wantPath: "/v1/messages", answer: "msg_up", usage: [2]int{9, 3},
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, nil)
			provider := test.upstream(g)
			provider.answers(test.script)
			response := g.post(test.path, ask(test.path, test.model, test.members))
			body := document(t, response, http.StatusOK)
			if body["id"] != test.answer || !strings.HasSuffix(body["model"].(string), "-test") || !strings.Contains(body["model"].(string), "/") {
				t.Errorf("answer = %s", response.Body)
			}
			sent := provider.last(t)
			if sent.path != test.wantPath || sent.body["routing"] != nil || strings.Contains(sent.body["model"].(string), "/") {
				t.Errorf("the provider got %s at %s", sent.raw, sent.path)
			}
			if outcome := g.reported(); outcome.PromptTokens != test.usage[0] || outcome.CompletionTokens != test.usage[1] || !outcome.UsageComplete || outcome.CachedInputTokens != 4 {
				t.Errorf("outcome = %+v", outcome)
			}
		})
	}

	t.Run("streams", func(t *testing.T) {
		g := newGateway(t, nil)
		g.openai.answers(responsesStream("pong"))
		g.anthropic.answers(anthropicStream("pong"))
		for path, model := range map[string]string{responsesPath: assistant, messagesPath: claude} {
			response := g.post(path, ask(path, model, `"stream":true`))
			events := parseEvents(t, response.Body.String())
			if first, last := events[0], events[len(events)-1]; first.name != first.data["type"] || strings.Contains(response.Body.String(), "[DONE]") ||
				last.name != "response.completed" && last.name != "message_stop" {
				t.Errorf("events = %s", response.Body)
			}
			if !strings.Contains(response.Body.String(), `resp_up`) && !strings.Contains(response.Body.String(), `msg_up`) {
				t.Errorf("the events are not those of the provider: %s", response.Body)
			}
			if outcome := g.reported(); outcome.PromptTokens != 9 || outcome.CompletionTokens != 3 || !outcome.UsageComplete || outcome.StatusCode != 200 {
				t.Errorf("%s: outcome = %+v", path, outcome)
			}
		}
	})
}

// Some models go on talking after they have called a function. Providers want the result
// right behind the message with the call, so there is only one place for such a text.
func TestTextAfterACallJoinsItsTurn(t *testing.T) {
	for path, request := range map[string]string{
		responsesPath: `{"model":"grok","input":[{"role":"user","content":"ping"},{"role":"assistant","content":[{"type":"output_text","text":"One."}]},
			{"type":"function_call","call_id":"a","name":"look","arguments":"{}"},{"role":"assistant","content":"Two."},
			{"type":"function_call","call_id":"b","name":"look","arguments":"{}"},
			{"type":"function_call_output","call_id":"a","output":"1"},{"type":"function_call_output","call_id":"b","output":"2"},{"role":"assistant","content":"Three."}]}`,
		messagesPath: `{"model":"grok","max_tokens":50,"messages":[{"role":"user","content":"ping"},{"role":"assistant","content":[{"type":"text","text":"One."},
			{"type":"tool_use","id":"a","name":"look","input":{}},{"type":"text","text":"Two."},{"type":"tool_use","id":"b","name":"look","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"1"},{"type":"tool_result","tool_use_id":"b","content":"2"}]},{"role":"assistant","content":"Three."}]}`,
		interactionsPath: `{"protocol_version":"v1","model":"grok","output":{"modalities":["text"]},"input":[
			{"id":"i1","type":"message","message":{"role":"user","content":[{"type":"input_text","text":"ping"}]}},
			{"id":"i2","type":"message","message":{"role":"assistant","content":[{"type":"output_text","text":"One."}]}},
			{"id":"i3","type":"function_call","function_call":{"call_id":"a","index":0,"name":"look","arguments":{}}},
			{"id":"i4","type":"message","message":{"role":"assistant","content":[{"type":"output_text","text":"Two."}]}},
			{"id":"i5","type":"function_call","function_call":{"call_id":"b","index":1,"name":"look","arguments":{}}},
			{"id":"i6","type":"function_result","function_result":{"call_id":"a","content":[{"type":"input_text","text":"1"}],"is_error":false}},
			{"id":"i7","type":"function_result","function_result":{"call_id":"b","content":[{"type":"input_text","text":"2"}],"is_error":false}},
			{"id":"i8","type":"message","message":{"role":"assistant","content":[{"type":"output_text","text":"Three."}]}}]}`,
	} {
		g := newGateway(t, nil)
		g.xai.answers(completion("pong"))
		document(t, g.post(path, request), http.StatusOK)
		var turns []string
		messages, _ := g.xai.last(t).body["messages"].([]any)
		for _, message := range messages {
			turn := at(message, "role").(string)
			switch content := at(message, "content").(type) {
			case string:
				turn += " " + content
			case []any:
				for _, part := range content {
					turn += " " + at(part, "text").(string)
				}
			}
			calls, _ := at(message, "tool_calls").([]any)
			for _, call := range calls {
				turn += " " + at(call, "id").(string)
			}
			turns = append(turns, turn)
		}
		if want := []string{"user ping", "assistant One. Two. a b", "tool 1", "tool 2", "assistant Three."}; !reflect.DeepEqual(turns, want) {
			t.Errorf("%s: the provider got %q, want %q", path, turns, want)
		}
	}
}

// A model can write arguments that are no JSON object. Its answer has been paid for, and
// the way out for the caller is to send it back with a complaint.
func TestCallsWithBrokenArguments(t *testing.T) {
	broken := completionOf(`{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"look","arguments":"{\"q\":"}}]},"finish_reason":"tool_calls"}`)
	for path, test := range map[string]struct {
		call         []any          // where the answer has it
		want, status map[string]any // members of the call and of the answer
		again        string         // the second request, with the answer in the history
	}{
		chatPath: {
			call: []any{"choices", 0, "message", "tool_calls", 0}, want: map[string]any{"function": map[string]any{"name": "look", "arguments": `{"q":`}},
			again: `{"model":"grok","messages":[{"role":"user","content":"hi"},%s,{"role":"tool","tool_call_id":"a","content":"no JSON"}]}`,
		},
		responsesPath: {
			call: []any{"output", 0}, want: map[string]any{"arguments": `{"q":`, "status": "incomplete"}, status: map[string]any{"status": "completed"},
			again: `{"model":"grok","input":[{"role":"user","content":"hi"},%s,{"type":"function_call_output","call_id":"a","output":"no JSON"}]}`,
		},
		messagesPath: {
			call: []any{"content", 0}, want: map[string]any{"input": map[string]any{"_raw_arguments": `{"q":`}}, status: map[string]any{"stop_reason": "tool_use"},
			again: `{"model":"grok","max_tokens":9,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[%s]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"no JSON"}]}]}`,
		},
		interactionsPath: {
			call: []any{"output", 0}, want: map[string]any{"status": "incomplete", "function_call": map[string]any{"call_id": "a", "index": 0.0, "name": "look", "arguments": nil}},
			status: map[string]any{"status": "incomplete", "incomplete_details": map[string]any{"reason": "invalid_function_call"}},
		},
	} {
		g := newGateway(t, nil)
		g.xai.answers(broken, completion("pong"))
		answer := document(t, g.post(path, ask(path, grok, "")), http.StatusOK)
		call, _ := at(answer, test.call...).(map[string]any)
		for name, want := range test.want {
			if !reflect.DeepEqual(call[name], want) {
				t.Errorf("%s: the %s of the call = %v, want %v", path, name, call[name], want)
			}
		}
		for name, want := range test.status {
			if !reflect.DeepEqual(answer[name], want) {
				t.Errorf("%s: %s = %v, want %v", path, name, answer[name], want)
			}
		}
		if test.again == "" {
			continue
		}
		said := any(call)
		if path == chatPath {
			said = at(answer, "choices", 0, "message")
		}
		encoded, _ := json.Marshal(said)
		document(t, g.post(path, fmt.Sprintf(test.again, encoded)), http.StatusOK)
		if sent := at(g.xai.last(t).body, "messages", 1, "tool_calls", 0, "function", "arguments"); sent != `{"_raw_arguments":"{\"q\":"}` {
			t.Errorf("%s: the provider got the arguments %v", path, sent)
		}
	}
}

// Many models think unless they are told not to. Who does not want to pay for that has
// to be heard in every format and by every provider.
func TestReasoningCanBeSwitchedOff(t *testing.T) {
	observed := guarded(policy("request", "observe", "")) // so that no provider gets the request as it is
	for path, members := range map[string]string{
		chatPath:         `"reasoning_effort":"none"`,
		responsesPath:    `"reasoning":{"effort":"none"}`,
		messagesPath:     `"thinking":{"type":"disabled"},"output_config":{"effort":"high"}`,
		interactionsPath: `"reasoning":{"mode":"disabled"}`,
	} {
		g := newGateway(t, observed)
		g.openai.answers(completion("pong"))
		g.anthropic.answers(anthropicMessageOf("pong"))
		document(t, g.post(path, ask(path, assistant, members)), http.StatusOK)
		document(t, g.post(path, ask(path, claude, members)), http.StatusOK)
		if effort := g.openai.last(t).body["reasoning_effort"]; effort != "none" {
			t.Errorf("%s: OpenAI got the effort %v", path, effort)
		}
		if thinking := at(g.anthropic.last(t).body, "thinking", "type"); thinking != "disabled" {
			t.Errorf("%s: Anthropic got the thinking %v", path, thinking)
		}
	}

	t.Run("for a model that never thinks", func(t *testing.T) {
		g := newGateway(t, func(cfg *config.Config) {
			cfg.Providers["xai"].Models["grok-test"] = config.ModelConfig{Modality: modality.ModalityChat, Capabilities: []modality.Capability{modality.CapabilityStreaming}}
		})
		g.xai.answers(completion("pong"))
		document(t, g.post(chatPath, ask(chatPath, grok, `"reasoning_effort":"none"`)), http.StatusOK)
		if effort, sent := g.xai.last(t).body["reasoning_effort"]; sent {
			t.Errorf("xAI got the effort %v", effort)
		}
		wantRefusal(t, g.post(chatPath, ask(chatPath, grok, `"reasoning_effort":"low"`)), http.StatusBadRequest, "capability_missing")
	})
}
