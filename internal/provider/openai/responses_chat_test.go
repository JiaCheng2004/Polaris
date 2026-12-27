package openai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const (
	testModel = "openai/gpt-6.2-sol"
	weather   = `"tools":[{"type":"function","function":{"name":"weather","parameters":{"type":"object"}}}]`
	question  = `"messages":[{"role":"user","content":"Rain in Paris?"}]`
)

// output is what a reasoning model says before it calls two functions.
const output = `[
	{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"first"},
	{"type":"message","id":"msg_1","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"I look "},{"type":"output_text","text":"it up."}]},
	{"type":"function_call","id":"fc_1","call_id":"call_1","name":"weather","arguments":"{\"city\":\"Paris\"}"},
	{"type":"reasoning","id":"rs_2","summary":[],"encrypted_content":"second"},
	{"type":"function_call","id":"fc_2","call_id":"call_2","name":"weather","arguments":"{}"}]`

const usage = `{"input_tokens":12000,"output_tokens":50,"total_tokens":12050,
	"input_tokens_details":{"cached_tokens":4000,"cache_write_tokens":7000,"cache_write_tokens_details":{"ttl_30m_tokens":3000,"ttl_12h_tokens":4000}},
	"output_tokens_details":{"reasoning_tokens":30}}`

func TestChatUsesTheResponsesAPIWhereItMust(t *testing.T) {
	t.Parallel()

	const (
		completions = "/v1/chat/completions"
		responses   = "/v1/responses"
	)
	content := func(part string) string { return `{"messages":[{"role":"user","content":[` + part + `]}]}` }
	for name, test := range map[string]struct{ model, request, path string }{
		"text":                 {testModel, `{"reasoning":{"effort":"high"},"temperature":1,"stop":["."],` + question + `}`, completions},
		"image":                {testModel, content(`{"type":"image_url","image_url":{"url":"https://x/y.png"}}`), completions},
		"stored PDF":           {testModel, content(`{"type":"file","file":{"file_id":"file-1","mime_type":"application/pdf"}}`), completions},
		"inline PDF":           {testModel, content(`{"type":"file","file":{"data":"AA==","mime_type":"application/pdf"}}`), completions},
		"functions":            {testModel, `{` + weather + `,` + question + `}`, responses},
		"results of calls":     {testModel, `{"messages":[{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"a","content":"1"}]}`, responses},
		"highest effort":       {testModel, `{"reasoning":{"effort":"max"},` + question + `}`, responses},
		"effort of old models": {"openai/gpt-5.4", `{"reasoning":{"effort":"max"},"stop":["."],` + question + `}`, completions},
		"audio":                {testModel, content(`{"type":"input_audio","input_audio":{"data":"AA==","format":"wav"}}`), responses},
		"stored table":         {testModel, content(`{"type":"file","file":{"file_id":"file-1","mime_type":"text/csv"}}`), responses},
		"inline text":          {testModel, content(`{"type":"document","document":{"data":"AA==","mime_type":"text/plain","filename":"a.txt"}}`), responses},
		"file of unknown type": {testModel, content(`{"type":"file","file":{"file_id":"file-1"}}`), responses},
		"audio-only family":    {"openai/gpt-audio-1.5", `{` + weather + `,` + question + `}`, completions},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, request := newRecordingClient(t, func(w http.ResponseWriter, r *http.Request) {
				body := `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`
				if r.URL.Path == responses {
					body = `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`
				}
				reply(http.StatusOK, "application/json", body)(w, r)
			})
			chat := chatRequest(t, test.request)
			chat.Model = test.model
			response, err := NewChatAdapter(client, test.model).Complete(t.Context(), chat)
			if err != nil {
				t.Fatal(err)
			}
			if request.path != test.path {
				t.Errorf("path = %s, want %s", request.path, test.path)
			}
			if got := response.Choices[0]; *got.Message.Content.Text != "ok" || got.FinishReason != "stop" || response.Model != test.model {
				t.Errorf("response = %#v", response)
			}
		})
	}
}

func TestReasoningEffortsOfModels(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ model, effort, want string }{
		{"gpt-5.4", "max", "xhigh"},
		{"gpt-5.5", "none", "none"},
		{"gpt-5.6-sol", "max", "max"},
		{"gpt-6-luna", "none", "none"},
		{"gpt-6.1-terra", "none", "none"},
		{"gpt-6.1-sol", "none", ""},
		{"gpt-6.2-sol", "none", ""},
		{"gpt-6.3-astra", "none", ""},
		{"gpt-6.3-astra", "minimal", "low"},
	} {
		for _, tools := range []string{"", weather + ","} {
			client, request := newRecordingClient(t, func(w http.ResponseWriter, r *http.Request) {
				body := `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`
				if strings.HasSuffix(r.URL.Path, "/responses") {
					body = `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`
				}
				reply(http.StatusOK, "application/json", body)(w, r)
			})
			chat := chatRequest(t, `{"reasoning":{"effort":"`+test.effort+`"},`+tools+question+`}`)
			chat.Model = "openai/" + test.model
			_, err := NewChatAdapter(client, "openai/"+test.model).Complete(t.Context(), chat)
			if test.want == "" {
				if apierror.From(err).Code != "disabled_reasoning_not_supported" || request.path != "" {
					t.Errorf("%s with %q: %v, sent to %q", test.model, test.effort, err, request.path)
				}
				continue
			}
			var sent struct {
				Effort    string `json:"reasoning_effort"`
				Reasoning struct {
					Effort string `json:"effort"`
				} `json:"reasoning"`
			}
			if jsonErr := json.Unmarshal(request.body, &sent); err != nil || jsonErr != nil || sent.Effort+sent.Reasoning.Effort != test.want {
				t.Errorf("%s with %q: sent %s (%v)", test.model, test.effort, request.body, err)
			}
		}
	}
}

func TestResponsesRequest(t *testing.T) {
	t.Parallel()

	client, request := newRecordingClient(t, reply(http.StatusOK, "application/json", `{"status":"completed","output":[]}`))
	_, err := NewChatAdapter(client, testModel).Complete(t.Context(), chatRequest(t, `{
		"max_tokens": 900, "temperature": 1, "top_p": 1, "metadata": {"user_id":"u"}, "reasoning": {"effort":"minimal"},
		`+weather+`, "tool_choice": "required",
		"response_format": {"type":"json_schema","json_schema":{"name":"s","description":"d","schema":{"type":"object"}}},
		"messages": [
			{"role":"system","content":"be brief"},
			{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AA==","format":"mp3"}}]},
			{"role":"assistant","content":"It rains."},
			{"role":"user","content":"And now?"},
			{"role":"assistant","content":null,"tool_calls":[{"id":"functions.now:0","type":"function","function":{"name":"weather","arguments":"{}"},"extra_content":{"google":{"thought_signature":"s"}}}]},
			{"role":"tool","tool_call_id":"functions.now:0","content":[{"type":"text","text":"sun"},{"type":"image_url","image_url":{"url":"https://x/y.png","detail":"low"}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"gpt-5.4-mini","input":[` +
		`{"content":"be brief","role":"system"},` +
		`{"content":[{"audio_url":"data:audio/mpeg;base64,AA==","type":"input_audio"}],"role":"user"},` +
		`{"content":"It rains.","phase":"final_answer","role":"assistant"},` +
		`{"content":"And now?","role":"user"},` +
		`{"arguments":"{}","call_id":"call_46735f3562ed61a2cf3fac45","name":"weather","type":"function_call"},` +
		`{"call_id":"call_46735f3562ed61a2cf3fac45","output":[{"text":"sun","type":"input_text"},{"detail":"low","image_url":"https://x/y.png","type":"input_image"}],"type":"function_call_output"}],` +
		`"tools":[{"description":"","name":"weather","parameters":{"type":"object"},"strict":false,"type":"function"}],"tool_choice":"required",` +
		`"text":{"format":{"description":"d","name":"s","schema":{"type":"object"},"strict":false,"type":"json_schema"}},` +
		`"reasoning":{"effort":"low"},"temperature":1,"top_p":1,"max_output_tokens":900,"user":"u","store":false}`
	if string(request.body) != want {
		t.Errorf("body = %s\nwant   %s", request.body, want)
	}
}

func TestResponsesRequestRefusesWhatOpenAIDoesNotTake(t *testing.T) {
	t.Parallel()

	user := func(part string) string {
		return `{` + weather + `,"messages":[{"role":"user","content":[` + part + `]}]}`
	}
	for code, request := range map[string]string{
		"stop_not_supported":        `{"stop":["."],` + weather + `,` + question + `}`,
		"hosted_tool_not_supported": `{"tools":[{"type":"hosted","hosted":{"name":"web_search"}}],` + question + `}`,
		"invalid_tool_choice":       `{"tool_choice":"some",` + weather + `,` + question + `}`,
		"unsupported_audio_format":  user(`{"type":"input_audio","input_audio":{"data":"AA==","format":"flac"}}`),
		"unsupported_file_source":   user(`{"type":"file","file":{"url":"https://x/a.txt"}}`),
		"unsupported_content":       `{` + weather + `,"messages":[{"role":"assistant","content":[{"type":"image_url","image_url":{"url":"https://x/y.png"}}]}]}`,
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			client, sent := newRecordingClient(t, reply(http.StatusOK, "application/json", `{}`))
			adapter := NewChatAdapter(client, testModel)
			_, err := adapter.Complete(t.Context(), chatRequest(t, request))
			wantCode(t, err, http.StatusBadRequest, code)
			_, err = adapter.Stream(t.Context(), chatRequest(t, request))
			wantCode(t, err, http.StatusBadRequest, code)
			if sent.path != "" {
				t.Errorf("the request was sent to %s", sent.path)
			}
		})
	}
}

// A complete answer, the same answer as a stream, and the history of the next
// request all hold the same.
func TestResponsesAnswerWithCalls(t *testing.T) {
	t.Parallel()

	request := chatRequest(t, `{`+weather+`,`+question+`}`)
	response := complete(t, request, `{"id":"resp_1","created_at":1741294021.0,"status":"completed","output":`+output+`,"usage":`+usage+`}`)
	thoughts := func(id, content string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"openai":{"reasoning":[{"id":%q,"encrypted_content":%q}]}}`, id, content))
	}
	want := &modality.ChatResponse{
		ID: "resp_1", Object: "chat.completion", Created: 1741294021, Model: request.Model,
		Choices: []modality.ChatChoice{{
			Message: modality.ChatMessage{Role: "assistant", Content: modality.NewTextContent("I look it up."), ToolCalls: []modality.ToolCall{
				{ID: "call_1", Type: "function", Function: modality.ToolCallFunction{Name: "weather", Arguments: `{"city":"Paris"}`}, ExtraContent: thoughts("rs_1", "first")},
				{ID: "call_2", Type: "function", Function: modality.ToolCallFunction{Name: "weather", Arguments: "{}"}, ExtraContent: thoughts("rs_2", "second")},
			}},
			FinishReason: "tool_calls",
		}},
		Usage: modality.Usage{
			PromptTokens: 12000, CompletionTokens: 50, TotalTokens: 12050, CachedInputTokens: 4000, CacheWrite5mTokens: 3000, CacheWrite1hTokens: 4000,
			ReasoningTokens: 30, Source: modality.TokenCountSourceProviderReported,
		},
	}
	if !reflect.DeepEqual(response, want) {
		t.Errorf("response = %#v\nwant       %#v", response, want)
	}

	streamed, err := streamed(t, request, events("completed", output, usage))
	if err != nil {
		t.Fatal(err)
	}
	if want.Object = "chat.completion.chunk"; !reflect.DeepEqual(streamed, want) {
		t.Errorf("streamed = %#v\nwant       %#v", streamed, want)
	}

	client, next := newRecordingClient(t, reply(http.StatusOK, "application/json", `{"status":"completed","output":[]}`))
	request.Messages = append(request.Messages, response.Choices[0].Message,
		modality.ChatMessage{Role: "tool", ToolCallID: "call_1", Content: modality.NewTextContent("yes")},
		modality.ChatMessage{Role: "tool", ToolCallID: "call_2", Content: modality.NewTextContent("no")})
	if _, err := NewChatAdapter(client, testModel).Complete(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	history := `"input":[{"content":"Rain in Paris?","role":"user"},` +
		`{"encrypted_content":"first","id":"rs_1","summary":[],"type":"reasoning"},` +
		`{"content":"I look it up.","phase":"commentary","role":"assistant"},` +
		`{"arguments":"{\"city\":\"Paris\"}","call_id":"call_1","name":"weather","type":"function_call"},` +
		`{"encrypted_content":"second","id":"rs_2","summary":[],"type":"reasoning"},` +
		`{"arguments":"{}","call_id":"call_2","name":"weather","type":"function_call"},` +
		`{"call_id":"call_1","output":"yes","type":"function_call_output"},` +
		`{"call_id":"call_2","output":"no","type":"function_call_output"}]`
	if !strings.Contains(string(next.body), history) {
		t.Errorf("body = %s\nwant   %s", next.body, history)
	}
}

func TestResponsesAnswerWithoutCalls(t *testing.T) {
	t.Parallel()

	const messages = `[{"type":"message","phase":"commentary","content":[{"type":"output_text","text":"One moment."}]},
		{"type":"reasoning","id":"rs_1","encrypted_content":"x"},
		{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"{\"rain\":true}"}]}]`
	const refusal = `[{"type":"message","content":[{"type":"refusal","refusal":"No."}]}]`
	for name, test := range map[string]struct {
		format, status, output string
		text, refusal, reason  string
	}{
		"remark and answer":   {"text", "completed", messages, "One moment.\n\n{\"rain\":true}", "", "stop"},
		"document":            {"json_object", "completed", messages, `{"rain":true}`, "", "stop"},
		"refusal":             {"text", "completed", refusal, "", "No.", "stop"},
		"only thoughts":       {"text", "incomplete", `[{"type":"reasoning","id":"rs_1","encrypted_content":"x"}]`, "", "", "length"},
		"output limit":        {"text", "incomplete", `[{"type":"message","content":[{"type":"output_text","text":"It"}]}]`, "It", "", "length"},
		"cut off by a filter": {"text", "incomplete\",\"incomplete_details\":{\"reason\":\"content_filter\"},\"x\":\"", `[]`, "", "", "content_filter"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := chatRequest(t, `{"response_format":{"type":"`+test.format+`"},`+weather+`,`+question+`}`)
			answers := map[string]*modality.ChatResponse{
				"complete": complete(t, request, `{"id":"r","status":"`+test.status+`","output":`+test.output+`}`),
			}
			var err error
			if answers["stream"], err = streamed(t, request, events(test.status, test.output, "null")); err != nil {
				t.Fatal(err)
			}
			for way, answer := range answers {
				choice := answer.Choices[0]
				text := ""
				if choice.Message.Content.Text != nil {
					text = *choice.Message.Content.Text
				}
				if text != test.text || choice.Message.Refusal != test.refusal || choice.FinishReason != test.reason || choice.Message.ToolCalls != nil {
					t.Errorf("%s: choice = %#v, text = %q", way, choice, text)
				}
			}
		})
	}
}

func TestResponsesAnswerFails(t *testing.T) {
	t.Parallel()

	const nameless = `[{"type":"function_call","call_id":"a","arguments":"{}"}]`
	const negative = `{"input_tokens":5,"input_tokens_details":{"cache_write_tokens":1,"cache_write_tokens_details":{"ttl_12h_tokens":2}}}`
	for name, test := range map[string]struct {
		body   string
		status int
		code   string
	}{
		"failed":             {`{"status":"failed","error":{"code":"rate_limit_exceeded","message":"slow down"}}`, http.StatusTooManyRequests, "rate_limit_exceeded"},
		"failed for nothing": {`{"status":"failed","error":null}`, http.StatusBadGateway, "provider_stream_error"},
		"still running":      {`{"status":"in_progress","output":[]}`, http.StatusBadGateway, "provider_invalid_response"},
		"empty object":       {`{}`, http.StatusBadGateway, "provider_invalid_response"},
		"nameless call":      {`{"status":"completed","output":` + nameless + `}`, http.StatusBadGateway, "provider_invalid_response"},
		"negative usage":     {`{"status":"completed","output":[],"usage":` + negative + `}`, http.StatusBadGateway, "provider_invalid_response"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, _ := newRecordingClient(t, reply(http.StatusOK, "application/json", test.body))
			_, err := NewChatAdapter(client, testModel).Complete(t.Context(), chatRequest(t, `{`+weather+`,`+question+`}`))
			wantCode(t, err, test.status, test.code)
		})
	}
	for name, test := range map[string]struct {
		body   string
		status int
		code   string
	}{
		"closed early":           {event(`{"type":"response.output_text.delta","delta":"It"}`), http.StatusBadGateway, "provider_incomplete_stream"},
		"failed":                 {event(`{"type":"response.failed","response":{"error":{"code":"server_error"}}}`), http.StatusBadGateway, "provider_server_error"},
		"error event":            {event(`{"type":"error","code":"rate_limit_exceeded","message":"slow down"}`), http.StatusTooManyRequests, "rate_limit_exceeded"},
		"broken event":           {event(`{"type":`), http.StatusBadGateway, "provider_stream_error"},
		"nameless call":          {events("completed", nameless, "null"), http.StatusBadGateway, "provider_invalid_response"},
		"negative usage":         {events("completed", "[]", negative), http.StatusBadGateway, "provider_invalid_response"},
		"text that is no string": {event(`{"type":"response.output_text.delta","delta":{}}`), http.StatusBadGateway, "provider_stream_error"},
		"arguments without call": {event(`{"type":"response.function_call_arguments.delta","delta":"{}"}`), http.StatusBadGateway, "provider_invalid_response"},
	} {
		t.Run("stream "+name, func(t *testing.T) {
			t.Parallel()
			_, err := streamed(t, chatRequest(t, `{`+weather+`,`+question+`}`), test.body)
			wantCode(t, err, test.status, test.code)
		})
	}
}

func complete(t *testing.T, request *modality.ChatRequest, body string) *modality.ChatResponse {
	t.Helper()
	client, _ := newRecordingClient(t, reply(http.StatusOK, "application/json", body))
	response, err := NewChatAdapter(client, testModel).Complete(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// streamed puts the chunks of a stream together.
func streamed(t *testing.T, request *modality.ChatRequest, body string) (*modality.ChatResponse, error) {
	t.Helper()
	client, sent := newRecordingClient(t, reply(http.StatusOK, "text/event-stream", body))
	stream, err := NewChatAdapter(client, testModel).Stream(t.Context(), request)
	if err != nil {
		return nil, err
	}
	if sent.path != "/v1/responses" || !strings.Contains(string(sent.body), `"stream":true,"store":false`) {
		t.Errorf("request = %s %s", sent.path, sent.body)
	}
	answer := &modality.ChatResponse{Choices: []modality.ChatChoice{{}}}
	choice, text := &answer.Choices[0], ""
	for chunk := range stream {
		if chunk.Err != nil {
			err = chunk.Err
			continue
		}
		answer.ID, answer.Object, answer.Created, answer.Model = chunk.ID, chunk.Object, chunk.Created, chunk.Model
		if chunk.Usage != nil {
			answer.Usage = *chunk.Usage
		}
		delta := chunk.Choices[0].Delta
		text += delta.Content
		choice.Message.Role += delta.Role
		choice.Message.Refusal += delta.Refusal
		for _, call := range delta.ToolCalls {
			if call.Index == len(choice.Message.ToolCalls) {
				choice.Message.ToolCalls = append(choice.Message.ToolCalls, modality.ToolCall{ID: call.ID, Type: call.Type, ExtraContent: call.ExtraContent})
			}
			choice.Message.ToolCalls[call.Index].Function.Name += call.Function.Name
			choice.Message.ToolCalls[call.Index].Function.Arguments += call.Function.Arguments
		}
		if reason := chunk.Choices[0].FinishReason; reason != nil {
			choice.FinishReason = *reason
		}
	}
	if text != "" {
		choice.Message.Content = modality.NewTextContent(text)
	}
	return answer, err
}

// events returns the stream in which OpenAI delivers output.
func events(status, output, usage string) string {
	var items []map[string]any
	if err := json.Unmarshal([]byte(output), &items); err != nil {
		panic(err)
	}
	var stream strings.Builder
	stream.WriteString(event(`{"type":"response.created","response":{"id":"resp_1","created_at":1741294021,"status":"in_progress","output":[]}}`))
	send := func(kind string, position int, member string, value any) {
		encoded, _ := json.Marshal(map[string]any{"type": kind, "output_index": position, member: value})
		stream.WriteString(event(string(encoded)))
	}
	pieces := func(kind string, position int, text string) {
		for _, piece := range strings.SplitAfter(text, " ") {
			send(kind, position, "delta", piece)
		}
	}
	for position, item := range items {
		begun := map[string]any{"arguments": ""}
		for member, value := range item {
			if member != "content" && member != "arguments" && member != "encrypted_content" {
				begun[member] = value
			}
		}
		send("response.output_item.added", position, "item", begun)
		content, _ := item["content"].([]any)
		for _, part := range content {
			part := part.(map[string]any)
			if text, ok := part["text"].(string); ok {
				pieces("response.output_text.delta", position, text)
			}
			if refusal, ok := part["refusal"].(string); ok {
				pieces("response.refusal.delta", position, refusal)
			}
		}
		if arguments, ok := item["arguments"].(string); ok {
			pieces("response.function_call_arguments.delta", position, arguments)
		}
		send("response.output_item.done", position, "item", item)
	}
	kind, _, _ := strings.Cut(status, `"`)
	stream.WriteString(event(`{"type":"response.` + kind + `","response":{"id":"resp_1","status":"` + status + `","output":` + output + `,"usage":` + usage + `}}`))
	return stream.String()
}

func event(data string) string {
	return "data: " + strings.Join(strings.Fields(data), " ") + "\n\n"
}
