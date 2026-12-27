package conversation

import (
	"encoding/json"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// The documents that clients of the vendors' own libraries read.
func TestDocuments(t *testing.T) {
	usage := &modality.Usage{
		PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CachedInputTokens: 40, CacheWrite5mTokens: 10, CacheWrite1hTokens: 5, ReasoningTokens: 8,
		Source: modality.TokenCountSourceProviderReported,
	}
	answer := said{
		text: "Looking.", calls: []modality.ToolCall{call("a", "look", `{"q":1}`)}, reason: "tool_calls", usage: usage,
		citations: []modality.Citation{{Kind: "url_citation", URL: "https://example.com", Title: "E"}},
	}
	refused := said{refusal: "No.", reason: "stop"}
	cutShort := said{calls: []modality.ToolCall{call("a", "look", `{"q":`)}, reason: "length"}
	filtered := said{text: "Hm", reason: "content_filter"}
	const noUsage = `{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0,"source":"unavailable","prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}`
	const noResponsesUsage = `{"input_tokens":0,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"output_tokens":0,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":0,"source":"unavailable"}`
	const noSettings = `"metadata":{},"instructions":null,"temperature":null,"top_p":null,"tool_choice":"auto","tools":[]`
	plainResponses := responsesSurface{settingsOf(&modality.ChatRequest{}, "")}

	for name, test := range map[string]struct {
		format surface
		answer said
		want   string
	}{
		"chat": {chatSurface{}, answer, `{"id":"chatcmpl-req","object":"chat.completion","created":1,"model":"acme/large","choices":[{"index":0,"finish_reason":"tool_calls",
			"message":{"role":"assistant","content":"Looking.","tool_calls":[{"id":"a","type":"function","function":{"name":"look","arguments":"{\"q\":1}"}}]},
			"citations":[{"kind":"url_citation","url":"https://example.com","title":"E"}]}],
			"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"cached_input_tokens":40,"cache_write_5m_tokens":10,"cache_write_1h_tokens":5,"reasoning_tokens":8,
				"source":"provider_reported","prompt_tokens_details":{"cached_tokens":40},"completion_tokens_details":{"reasoning_tokens":8}}}`},
		"chat refusal": {chatSurface{}, refused, `{"id":"chatcmpl-req","object":"chat.completion","created":1,"model":"acme/large","choices":[{"index":0,"finish_reason":"stop",
			"message":{"role":"assistant","content":null,"refusal":"No."}}],"usage":` + noUsage + `}`},
		"responses": {responsesSurface{settingsOf(&modality.ChatRequest{
			Metadata: map[string]string{"trace": "1"}, Temperature: new(0.5), ToolChoice: json.RawMessage(`"required"`),
			Tools: []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "look"}}, {Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "web_search"}}},
		}, "Be brief.")}, answer, `{"id":"resp_req","object":"response","created_at":1,"status":"completed","model":"acme/large","error":null,"incomplete_details":null,
			"output":[{"id":"msg_req_0","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Looking.","logprobs":[],
				"annotations":[{"type":"url_citation","url":"https://example.com","title":"E","start_index":8,"end_index":8}]}]},
				{"id":"fc_req_1","type":"function_call","status":"completed","call_id":"a","name":"look","arguments":"{\"q\":1}"}],
			"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":15},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":8},"total_tokens":120,"source":"provider_reported"},"output_text":"Looking.","parallel_tool_calls":true,"store":false,"metadata":{"trace":"1"},
			"instructions":"Be brief.","temperature":0.5,"top_p":null,"tool_choice":"required",
			"tools":[{"type":"function","name":"look","parameters":{"type":"object","properties":{}},"strict":false},{"type":"web_search"}]}`},
		"responses refusal": {plainResponses, refused, `{"id":"resp_req","object":"response","created_at":1,"status":"completed","model":"acme/large","error":null,"incomplete_details":null,
			"output":[{"id":"msg_req_0","type":"message","role":"assistant","status":"completed","content":[{"type":"refusal","refusal":"No."}]}],"usage":` + noResponsesUsage + `,"parallel_tool_calls":true,"store":false,` + noSettings + `}`},
		"responses cut off": {plainResponses, cutShort, `{"id":"resp_req","object":"response","created_at":1,"status":"incomplete","model":"acme/large","error":null,"incomplete_details":{"reason":"max_output_tokens"},
			"output":[{"id":"fc_req_0","type":"function_call","status":"incomplete","call_id":"a","name":"look","arguments":"{\"q\":"}],"usage":` + noResponsesUsage + `,"parallel_tool_calls":true,"store":false,` + noSettings + `}`},
		"messages": {messagesSurface{}, answer, `{"id":"msg_req","type":"message","role":"assistant","model":"acme/large","content":[{"type":"text","text":"Looking."},
			{"type":"tool_use","id":"a","name":"look","input":{"q":1}}],"stop_reason":"tool_use","stop_sequence":null,
			"usage":{"input_tokens":45,"cache_creation_input_tokens":15,"cache_read_input_tokens":40,"output_tokens":20,"source":"provider_reported"}}`},
		"messages refusal": {messagesSurface{}, refused, `{"id":"msg_req","type":"message","role":"assistant","model":"acme/large","content":[{"type":"text","text":"No."}],"stop_reason":"refusal","stop_sequence":null,
			"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0,"source":"unavailable"}}`},
		"messages cut off": {messagesSurface{}, cutShort, `{"id":"msg_req","type":"message","role":"assistant","model":"acme/large","content":[{"type":"tool_use","id":"a","name":"look","input":{"_raw_arguments":"{\"q\":"}}],
			"stop_reason":"max_tokens","stop_sequence":null,"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0,"source":"unavailable"}}`},
		"messages with calls after an ordinary stop": {messagesSurface{}, said{calls: []modality.ToolCall{call("a", "look", "{}")}, reason: "stop"}, `{"id":"msg_req","type":"message","role":"assistant","model":"acme/large",
			"content":[{"type":"tool_use","id":"a","name":"look","input":{}}],"stop_reason":"tool_use","stop_sequence":null,
			"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0,"source":"unavailable"}}`},
		"responses with half a text": {plainResponses, said{text: "Hm", reason: "length"}, `{"id":"resp_req","object":"response","created_at":1,"status":"incomplete","model":"acme/large","error":null,"incomplete_details":{"reason":"max_output_tokens"},
			"output":[{"id":"msg_req_0","type":"message","role":"assistant","status":"incomplete","content":[{"type":"output_text","text":"Hm","logprobs":[],"annotations":[]}]}],"usage":` + noResponsesUsage + `,"output_text":"Hm","parallel_tool_calls":true,"store":false,` + noSettings + `}`},
		"messages filtered": {messagesSurface{}, filtered, `{"id":"msg_req","type":"message","role":"assistant","model":"acme/large","content":[{"type":"text","text":"Hm"}],"stop_reason":"refusal","stop_sequence":null,
			"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0,"source":"unavailable"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			got, _ := json.Marshal(unary(t, test.format, test.answer.whole()))
			if want := compact(t, test.want); string(got) != want {
				t.Errorf("document =\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// OpenAI tells the usage only if the caller asks for it. Polaris does so unless the
// caller declines.
// Every piece is sent once, and the end of a choice stands alone.
func TestChatStreamChunks(t *testing.T) {
	reason := "stop"
	last := says(" there")
	last.Choices[0].FinishReason, last.Choices[0].Citations = &reason, []modality.Citation{{Kind: "url_citation", URL: "https://example.com"}}
	events, err := streamed(t, chatSurface{}, []modality.ChatChunk{says("Hi"), last})
	if err != nil {
		t.Fatal(err)
	}
	var sent []any
	for _, event := range events {
		sent = append(sent, at(event.data, "choices", 0))
	}
	want := `[{"delta":{"content":"Hi","role":"assistant"},"finish_reason":null,"index":0},{"delta":{"content":" there"},"finish_reason":null,"index":0},
		{"citations":[{"kind":"url_citation","url":"https://example.com"}],"delta":{},"finish_reason":"stop","index":0},null]`
	if encoded, _ := json.Marshal(sent); string(encoded) != compact(t, want) {
		t.Errorf("chunks = %s", encoded)
	}
}

func TestChatStreamUsage(t *testing.T) {
	answer := said{text: "Hi", reason: "stop", usage: &modality.Usage{PromptTokens: 1, CompletionTokens: 1}}
	for hidden, want := range map[bool]int{false: 1, true: 0} {
		events, err := streamed(t, chatSurface{hideUsage: hidden}, []modality.ChatChunk{says("Hi"), {Choices: ends("stop").Choices, Usage: answer.usage}})
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, event := range events {
			if event.data["usage"] != nil {
				found++
			}
		}
		if found != want {
			t.Errorf("hidden = %t: %d chunks have the usage: %+v", hidden, found, events)
		}
	}
}
