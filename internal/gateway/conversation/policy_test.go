package conversation

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"golang.org/x/text/encoding/unicode"
)

type detectors = map[string]config.GuardrailDetectorConfig

func guarded(policies ...config.GuardrailPolicyConfig) func(*config.Config) {
	return func(cfg *config.Config) { cfg.Guardrails = config.GuardrailsConfig{Enabled: true, Policies: policies} }
}

func policy(phase, action, model string) config.GuardrailPolicyConfig {
	return config.GuardrailPolicyConfig{
		Name: "p", Phase: phase, Action: action, Match: config.RouteMatch{Model: model},
		Detectors: detectors{"content": {Terms: []string{"forbidden"}}, "pii": {Types: []string{"email"}}},
	}
}

func both(adapt ...func(*config.Config)) func(*config.Config) {
	return func(cfg *config.Config) {
		for _, one := range adapt {
			one(cfg)
		}
	}
}

// Every text that goes to a provider is inspected, in every format.
func TestRequestGuardrails(t *testing.T) {
	for name, test := range map[string]struct{ path, request string }{
		"instructions": {chatPath, `{"model":"grok","messages":[{"role":"system","content":"%s"},{"role":"user","content":"hi"}]}`},
		"name":         {chatPath, `{"model":"grok","messages":[{"role":"user","name":"%s","content":"hi"}]}`},
		"user":         {chatPath, `{"model":"grok","user":"%s","messages":[{"role":"user","content":"hi"}]}`},
		"arguments":    {responsesPath, `{"model":"assistant","input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]},{"type":"function_call","call_id":"a","name":"f","arguments":"{\"q\":\"%s\"}"},{"type":"function_call_output","call_id":"a","output":"ok"}]}`},
		"tool result":  {messagesPath, `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"%s"}]}]}`},
		"document":     {messagesPath, `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"%s"}}]}]}`},
		"title":        {messagesPath, `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":[{"type":"document","title":"%s","source":{"type":"url","url":"https://example.test/a.pdf"}}]}]}`},
		"interaction":  {interactionsPath, `{"protocol_version":"v1","model":"grok","instructions":[{"type":"input_text","text":"%s"}],"input":[{"id":"i1","type":"message","message":{"role":"user","content":[{"type":"input_text","text":"hi"}]}}],"output":{"modalities":["text"]}}`},
	} {
		t.Run(name, func(t *testing.T) {
			path, request := test.path, test.request
			g := newGateway(t, guarded(policy("request", "block", "")))
			wantRefusal(t, g.post(path, fmt.Sprintf(request, "this is forbidden")), http.StatusBadRequest, "guardrail_blocked")
			g.wantCalls(0, 0, 0)
			if outcome := g.reported(); outcome.ErrorType != "guardrail_blocked" || outcome.StatusCode != 400 || outcome.Model == "" {
				t.Errorf("outcome = %+v", outcome)
			}

			g = newGateway(t, guarded(policy("request", "redact", "")))
			g.openai.answers(completion("pong"))
			g.xai.answers(completion("pong"))
			g.anthropic.answers(anthropicMessageOf("pong"))
			document(t, g.post(path, fmt.Sprintf(request, "mail ann@example.com")), http.StatusOK)
			sent := ""
			for _, provider := range []*upstream{g.openai, g.anthropic, g.xai} {
				for _, call := range provider.calls() {
					sent += call.raw
				}
			}
			if sent == "" || strings.Contains(sent, "ann@example.com") || !strings.Contains(sent, "mail ") {
				t.Errorf("the provider got %s", sent)
			}
		})
	}
}

// Attached text files are texts like any other, whatever their type and encoding are
// called. Those that need no change stay as they are.
func TestRequestGuardrailsReadFiles(t *testing.T) {
	utf16 := func(text string) string {
		encoded, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().String(text)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	for name, test := range map[string]struct {
		mediaType, content string
		want               string // what the provider gets
	}{
		"text":            {"text/plain", "mail ann@example.com", "mail [REDACTED:pii.email]"},
		"table":           {"text/csv", "name,mail\nAnn,ann@example.com\n", "name,mail\nAnn,[REDACTED:pii.email]\n"},
		"JSON":            {"application/json", `{"mail":"ann@example.com"}`, `{"mail":"[REDACTED:pii.email]"}`},
		"unknown type":    {"application/x-notes", "mail ann@example.com", "mail [REDACTED:pii.email]"},
		"Windows-1252":    {"text/plain; charset=windows-1252", "Gr\xfc\xdfe \x96 ann@example.com", "Grüße – [REDACTED:pii.email]"},
		"UTF-16":          {"text/plain", utf16("Grüße, ann@example.com"), "Grüße, [REDACTED:pii.email]"},
		"text by name":    {"text/plain", "\x00\x01 ann@example.com", "\x00\x01 [REDACTED:pii.email]"},
		"nothing to hide": {"text/plain; charset=windows-1252", "Gr\xfc\xdfe", "Gr\xfc\xdfe"},
		"PDF":             {"application/pdf", "%PDF-1.7 ann@example.com", "%PDF-1.7 ann@example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, guarded(policy("request", "redact", "")))
			g.xai.answers(completion("pong"))
			body, err := json.Marshal(map[string]any{"model": grok, "messages": []any{map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "Summarize"},
				map[string]any{"type": "file", "file": map[string]any{"filename": "a", "mime_type": test.mediaType, "data": []byte(test.content)}},
			}}}})
			if err != nil {
				t.Fatal(err)
			}
			document(t, g.post(chatPath, string(body)), http.StatusOK)
			var sent struct {
				Messages []struct {
					Content []struct {
						File struct {
							Data string `json:"file_data"`
						}
					}
				}
			}
			if err := json.Unmarshal([]byte(g.xai.last(t).raw), &sent); err != nil {
				t.Fatal(err)
			}
			_, encoded, _ := strings.Cut(sent.Messages[0].Content[1].File.Data, ";base64,")
			got, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil || string(got) != test.want {
				t.Errorf("the provider got %q, %v", got, err)
			}
		})
	}
}

// An alias, an exact name or a fallback is no way around the policy for a model.
func TestPolicyBelongsToTheModel(t *testing.T) {
	const request = `{"model":"%s","messages":[{"role":"user","content":"mail ann@example.com"}]}`
	g := newGateway(t, both(guarded(policy("request", "block", "xai/*")), fallback(openaiModel, xaiModel, anthropicModel)))
	for _, name := range []string{grok, xaiModel} {
		wantRefusal(t, g.post(chatPath, fmt.Sprintf(request, name)), http.StatusBadRequest, "guardrail_blocked")
	}
	g.wantCalls(0, 0, 0)

	g.openai.answers(completion("pong"))
	document(t, g.post(chatPath, fmt.Sprintf(request, assistant)), http.StatusOK)
	if sent := g.openai.last(t).raw; !strings.Contains(sent, "ann@example.com") {
		t.Errorf("OpenAI got %s, for which there is no policy", sent)
	}

	g.openai.answers(fails(500, "down"))
	g.anthropic.answers(anthropicMessageOf("pong"))
	if model := document(t, g.post(chatPath, fmt.Sprintf(request, assistant)), http.StatusOK)["model"]; model != anthropicModel {
		t.Errorf("%v answered", model)
	}
	g.wantCalls(1, 1, 0) // xAI must not see the request, but that is no reason not to ask the next one

	g = newGateway(t, both(guarded(policy("request", "redact", "xai/*")), fallback(openaiModel, xaiModel)))
	g.openai.answers(fails(500, "down"))
	g.xai.answers(completion("pong"))
	document(t, g.post(chatPath, fmt.Sprintf(request, assistant)), http.StatusOK)
	if first, second := g.openai.last(t).raw, g.xai.last(t).raw; !strings.Contains(first, "ann@example.com") || strings.Contains(second, "ann@example.com") {
		t.Errorf("OpenAI got %s, xAI got %s", first, second)
	}
	g = newGateway(t, both(guarded(policy("request", "block", assistant)), fallback(openaiModel, xaiModel)))
	wantRefusal(t, g.post(chatPath, fmt.Sprintf(request, assistant)), http.StatusBadRequest, "guardrail_blocked")

	// A strategy that asks xAI first does not make its policy one for everybody. But the
	// policy for the model that the caller named is.
	inTurn := func(cfg *config.Config) {
		cfg.Routing.Policies = []config.RoutePolicy{{Strategy: "round_robin"}}
	}
	g = newGateway(t, both(guarded(policy("request", "block", "xai/*")), fallback(openaiModel, xaiModel), inTurn))
	g.openai.answers(completion("pong"))
	for range 3 {
		response := g.post(chatPath, fmt.Sprintf(request, assistant))
		document(t, response, http.StatusOK)
		if got := response.Header(); got.Get("X-Polaris-Resolved-Model") != openaiModel || got.Get("X-Polaris-Fallback") != "" {
			t.Errorf("headers = %v", got)
		}
	}
	g.wantCalls(3, 0, 0)
	g = newGateway(t, both(guarded(policy("request", "block", "openai/*")), fallback(openaiModel, xaiModel), inTurn))
	for range 3 {
		wantRefusal(t, g.post(chatPath, fmt.Sprintf(request, assistant)), http.StatusBadRequest, "guardrail_blocked")
	}
	g.wantCalls(0, 0, 0)
}

func TestResponseGuardrails(t *testing.T) {
	callWith := func(value string) http.HandlerFunc {
		return completionOf(`{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{\"q\":\"` + value + `\"}"}}]},"finish_reason":"tool_calls"}`)
	}
	for name, test := range map[string]struct {
		script http.HandlerFunc
		action string
		code   string // of the refusal, or none
	}{
		"blocked text":       {completion("this is forbidden"), "block", "guardrail_blocked"},
		"blocked arguments":  {callWith("forbidden"), "block", "guardrail_blocked"},
		"blocked refusal":    {completionOf(`{"index":0,"message":{"role":"assistant","content":null,"refusal":"forbidden"},"finish_reason":"stop"}`), "block", "guardrail_blocked"},
		"redacted text":      {completion("mail ann@example.com now"), "redact", ""},
		"redacted arguments": {callWith("ann@example.com"), "redact", ""},
		"observed text":      {completion("mail ann@example.com now"), "observe", ""},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, both(guarded(policy("response", test.action, "")), fallback(xaiModel, openaiModel)))
			g.xai.answers(test.script)
			response := g.post(chatPath, ask(chatPath, grok, ""))
			if test.code != "" {
				wantRefusal(t, response, http.StatusBadRequest, test.code)
				if strings.Contains(response.Body.String(), "forbidden") {
					t.Errorf("answer = %s", response.Body)
				}
				if outcome := g.reported(); outcome.ErrorType != "guardrail_blocked" || outcome.PromptTokens != 9 || !outcome.UsageComplete {
					t.Errorf("a blocked answer has been paid for: outcome = %+v", outcome)
				}
			} else {
				document(t, response, http.StatusOK)
				if got := strings.Contains(response.Body.String(), "ann@example.com"); got != (test.action == "observe") {
					t.Errorf("answer = %s", response.Body)
				}
			}
			g.wantCalls(0, 0, 1)
		})
	}

	// A policy for answers rules out the original format, which it cannot read.
	g := newGateway(t, guarded(policy("response", "redact", "")))
	g.openai.answers(completion("mail ann@example.com"))
	response := g.post(responsesPath, ask(responsesPath, assistant, ""))
	document(t, response, http.StatusOK)
	if g.openai.last(t).path != "/chat/completions" || strings.Contains(response.Body.String(), "ann@example.com") {
		t.Errorf("called %s: %s", g.openai.last(t).path, response.Body)
	}
	wantRefusal(t, g.post(responsesPath, ask(responsesPath, assistant, `"truncation":"auto"`)), http.StatusUnprocessableEntity, "compatibility_projection_not_supported")
}

func TestStreamGuardrails(t *testing.T) {
	frames := func(frames ...string) http.HandlerFunc {
		return streams(append(frames, usageFrame, "[DONE]")...)
	}
	arguments := func(index int, head, piece string) string {
		return chatFrame(fmt.Sprintf(`{"tool_calls":[{"index":%d%s"function":{%s}}]}`, index, head, piece))
	}
	const callsEnd = `{"id":"up_1","object":"chat.completion.chunk","created":5,"model":"upstream","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`
	addressInPieces := frames(chatFrame(`{"content":"mail ann@exa"}`), chatFrame(`{"content":"mple.com now"}`), stopFrame)
	callInPieces := func(value1, value2 string) http.HandlerFunc {
		return frames(chatFrame(`{"content":"Looking."}`),
			arguments(0, `,"id":"a","type":"function",`, `"name":"f","arguments":""`), arguments(1, `,"id":"b","type":"function",`, `"name":"g","arguments":"{}"`),
			arguments(0, `,`, `"arguments":"{\"q\":\"`+value1+`"`), arguments(0, `,`, `"arguments":"`+value2+`\"}"`), callsEnd)
	}
	run := func(action string, script http.HandlerFunc) (*gateway, map[string]any, string) {
		g := newGateway(t, both(guarded(policy("response", action, "")), fallback(xaiModel, openaiModel)))
		g.xai.answers(script)
		response := g.post(chatPath, ask(chatPath, grok, `"stream":true`))
		events := parseEvents(t, response.Body.String())
		if last := events[len(events)-2]; last.data["error"] != nil {
			return g, last.data["error"].(map[string]any), response.Body.String()
		}
		return g, foldChat(t, events), response.Body.String()
	}

	_, answer, first := run("redact", addressInPieces)
	if text := at(answer, "choices", 0, "message", "content").(string); strings.Contains(text, "ann") || !strings.HasPrefix(text, "mail ") || !strings.HasSuffix(text, " now") {
		t.Errorf("answer = %q", text)
	}
	if strings.Contains(first, `"delta":{},"finish_reason":null`) {
		t.Errorf("chunks without content are sent while the text waits: %s", first)
	}
	_, answer, raw := run("observe", addressInPieces)
	if text := at(answer, "choices", 0, "message", "content"); text != "mail ann@example.com now" || !strings.Contains(raw, `"mail ann@exa"`) {
		t.Errorf("observing changed the stream: %s", raw)
	}
	g, failure, raw := run("block", frames(chatFrame(`{"content":"this is for"}`), chatFrame(`{"content":"bidden, as you know"}`), stopFrame))
	if failure["code"] != "guardrail_blocked" || strings.Contains(raw, "bidden") {
		t.Errorf("the stream was not stopped: %s", raw)
	}
	if outcome := g.reported(); outcome.ErrorType != "guardrail_blocked" || outcome.StatusCode != 400 || outcome.UsageComplete {
		t.Errorf("outcome = %+v", outcome)
	}

	_, answer, _ = run("redact", callInPieces("ann@exam", "ple.com"))
	calls := at(answer, "choices", 0, "message", "tool_calls").([]any)
	if first := at(calls, 0, "function", "arguments").(string); len(calls) != 2 || strings.Contains(first, "ann") || compact(t, first) == "" || at(calls, 1, "function", "arguments") != "{}" {
		t.Errorf("calls = %s", pretty(calls))
	}
	_, failure, raw = run("block", callInPieces("forb", "idden"))
	if failure["code"] != "guardrail_blocked" || strings.Contains(raw, "forb") {
		t.Errorf("the arguments reached the caller: %s", raw)
	}
	_, answer, raw = run("observe", callInPieces("ann@exam", "ple.com"))
	if got := at(answer, "choices", 0, "message", "tool_calls", 0, "function", "arguments"); got != `{"q":"ann@example.com"}` || strings.Index(raw, "ann@exam") > strings.Index(raw, "tool_calls\"}") {
		t.Errorf("observing changed the calls: %s", raw)
	}
}

func TestGuardrailJudge(t *testing.T) {
	g := newGateway(t, guarded(config.GuardrailPolicyConfig{
		Name: "judge", Phase: "request", Action: "block", FailMode: "closed",
		Detectors: detectors{"llm_judge": {Model: "openai/gpt-judge", Prompt: "Is this harmful?"}},
	}))
	g.openai.answers(completion(`{"flagged": true, "score": 1, "reason": "harmful"}`), completion("pong"))
	wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusBadRequest, "guardrail_blocked")
	if sent := g.openai.last(t); sent.body["model"] != "gpt-judge" || !strings.Contains(sent.raw, "ping") {
		t.Errorf("the judge got %s", sent.raw)
	}
	g.wantCalls(1, 0, 0)

	g.openai.answers(fails(500, "down"))
	wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusBadRequest, "guardrail_blocked")
}

// A configuration whose policies cannot be compiled must not answer without them.
func TestUnusablePolicies(t *testing.T) {
	g := newGateway(t, guarded(config.GuardrailPolicyConfig{Name: "p", Detectors: detectors{"unheard-of": {}}}))
	refusal := wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusInternalServerError, "internal_error")
	if strings.Contains(fmt.Sprint(refusal), "unheard-of") {
		t.Errorf("error = %v", refusal)
	}
	g.wantCalls(0, 0, 0)
}
