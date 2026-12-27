package anthropic

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func translate(t *testing.T, req *modality.ChatRequest) map[string]json.RawMessage {
	t.Helper()
	adapter := NewChatAdapter(nil, testModel, 4096)
	payload, err := adapter.translateRequest(req, false)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatal(err)
	}
	return members
}

func requireRejected(t *testing.T, req *modality.ChatRequest, code string) {
	t.Helper()
	_, err := NewChatAdapter(nil, testModel, 4096).translateRequest(req, false)
	requireAPIError(t, err, code)
}

func TestTranslateMessages(t *testing.T) {
	t.Parallel()

	enabled := true
	members := translate(t, &modality.ChatRequest{Model: testModel, Messages: []modality.ChatMessage{
		{Role: "system", Content: modality.NewTextContent("One.")},
		{Role: "user", Content: modality.NewPartContent(
			modality.ContentPart{Type: "text", Text: "Compare"},
			modality.ContentPart{Type: "text"},
			modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "data:image/png;base64,aGk"}},
			modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "https://example.com/a.png"}},
			modality.ContentPart{Type: "document", Document: &modality.FilePart{Data: "JVBERg==", MimeType: "application/pdf", Filename: "a.pdf", Citations: &enabled}},
			modality.ContentPart{Type: "file", File: &modality.FilePart{Data: "aGk=", MimeType: "text/markdown", Filename: "a.md"}},
			modality.ContentPart{Type: "file", File: &modality.FilePart{FileID: "file_1", MimeType: "image/png"}},
		)},
		{Role: "assistant", Content: modality.NewTextContent(""), ToolCalls: []modality.ToolCall{
			{ID: "functions.now:0", Type: "function", Function: modality.ToolCallFunction{Name: "now", Arguments: ""}},
			{ID: "b", Type: "function", Function: modality.ToolCallFunction{Name: "add", Arguments: `{"n":12345678901234567890}`}},
		}},
		{Role: "tool", ToolCallID: "functions.now:0", Content: modality.NewTextContent("noon")},
		{Role: "tool", ToolCallID: "b", Content: modality.NewPartContent(modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "https://example.com/b.png"}})},
		{Role: "system", Content: modality.NewTextContent("Two.")},
	}})
	assertJSON(t, members["system"], `"One.\n\nTwo."`)
	assertJSON(t, members["messages"], `[
		{"role":"user","content":[
			{"type":"text","text":"Compare"},
			{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGk="}},
			{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}},
			{"type":"document","title":"a.pdf","source":{"type":"base64","media_type":"application/pdf","data":"JVBERg=="},"citations":{"enabled":true}},
			{"type":"document","title":"a.md","source":{"type":"text","media_type":"text/plain","data":"hi"}},
			{"type":"image","source":{"type":"file","file_id":"file_1"}}
		]},
		{"role":"assistant","content":[
			{"type":"tool_use","id":"call_46735f3562ed61a2cf3fac45","name":"now","input":{}},
			{"type":"tool_use","id":"b","name":"add","input":{"n":12345678901234567890}}
		]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_46735f3562ed61a2cf3fac45","content":"noon"}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","content":[{"type":"image","source":{"type":"url","url":"https://example.com/b.png"}}]}]}
	]`)
	if messages := string(members["messages"]); !strings.Contains(messages, `"n":12345678901234567890}`) {
		t.Errorf("large integer lost precision: %s", messages)
	}
}

func TestTranslateToolsAndChoice(t *testing.T) {
	t.Parallel()

	tools := []modality.ToolDefinition{
		{Type: "function", Function: modality.FunctionDefinition{Name: "now", Description: "Tell the time"}},
		{Type: "function", Function: modality.FunctionDefinition{Name: "add", Parameters: json.RawMessage(`{"properties":{"n":{"type":"integer"}}}`), Strict: true}},
		{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "web_search", Config: map[string]any{"max_uses": 2, "name": "ignored"}}},
		{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "url_context"}},
		{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "code_interpreter"}},
	}
	for choice, want := range map[string]string{
		``: ``, `"auto"`: `{"type":"auto"}`, `"none"`: `{"type":"none"}`, `"required"`: `{"type":"any"}`,
		`{"type":"function","function":{"name":"now"}}`: `{"type":"tool","name":"now"}`,
	} {
		request := userRequest("Hello")
		request.Tools, request.ToolChoice = tools, json.RawMessage(choice)
		members := translate(t, request)
		if want == "" {
			if members["tool_choice"] != nil {
				t.Errorf("tool_choice = %s, want it left out", members["tool_choice"])
			}
		} else {
			assertJSON(t, members["tool_choice"], want)
		}
		assertJSON(t, members["tools"], `[
			{"name":"now","description":"Tell the time","input_schema":{"type":"object","properties":{}}},
			{"name":"add","input_schema":{"type":"object","properties":{"n":{"type":"integer"}}},"strict":true},
			{"type":"web_search_20250305","name":"web_search","max_uses":2},
			{"type":"web_fetch_20250910","name":"web_fetch"},
			{"type":"code_execution_20250825","name":"code_execution"}
		]`)
	}

	unsupported := userRequest("Hello")
	unsupported.Tools = []modality.ToolDefinition{{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "mcp"}}}
	requireRejected(t, unsupported, "hosted_tool_not_supported")

	invalid := userRequest("Hello")
	invalid.Tools, invalid.ToolChoice = tools, json.RawMessage(`"sometimes"`)
	requireRejected(t, invalid, "invalid_tool_choice")
}

func TestTranslateForwardsOnlyTheUserIDFromMetadata(t *testing.T) {
	t.Parallel()

	request := userRequest("Hello")
	request.Metadata = map[string]string{"user_id": "u-1", "team": "search"}
	assertJSON(t, translate(t, request)["metadata"], `{"user_id":"u-1"}`)

	request.Metadata = map[string]string{"team": "search"}
	if metadata := translate(t, request)["metadata"]; metadata != nil {
		t.Errorf("metadata = %s, want it left out", metadata)
	}
}

func TestTranslateResponseFormat(t *testing.T) {
	t.Parallel()

	request := userRequest("Hello")
	request.ResponseFormat = &modality.ResponseFormat{Type: "json_schema", JSONSchema: &modality.JSONSchemaWrapper{Name: "answer", Schema: json.RawMessage(`{"type":"object"}`)}}
	request.Reasoning = &modality.ReasoningOptions{Effort: "low"}
	assertJSON(t, translate(t, request)["output_config"], `{"effort":"low","format":{"type":"json_schema","schema":{"type":"object"}}}`)

	for _, format := range []modality.ResponseFormat{{Type: "json_object"}, {Type: "json_schema"}, {Type: "json_schema", JSONSchema: &modality.JSONSchemaWrapper{Name: "answer"}}} {
		request.ResponseFormat = &format
		requireRejected(t, request, "response_format_not_supported")
	}
}

func TestTranslateRejectsUnusableContent(t *testing.T) {
	t.Parallel()

	for code, part := range map[string]modality.ContentPart{
		"invalid_image_data_uri":  {Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "data:image/png;base64,@@"}},
		"unsupported_audio_input": {Type: "input_audio", InputAudio: &modality.InputAudioPart{Data: "aGk=", Format: "wav"}},
		"missing_mime_type":       {Type: "file", File: &modality.FilePart{Data: "aGk="}},
		"invalid_file":            {Type: "file", File: &modality.FilePart{}},
		"invalid_image":           {Type: "image_url"},
		"invalid_content_part":    {Type: "video"},
	} {
		requireRejected(t, &modality.ChatRequest{Model: testModel, Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewPartContent(part)}}}, code)
	}
}

func TestRequestBetasFollowContent(t *testing.T) {
	t.Parallel()

	computer := []modality.ToolDefinition{{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "computer_use"}}}
	for name, test := range map[string]struct {
		part  modality.ContentPart
		tools []modality.ToolDefinition
		want  []string
	}{
		"text":              {part: modality.ContentPart{Type: "text", Text: "Hello"}},
		"function":          {part: modality.ContentPart{Type: "text", Text: "Hello"}, tools: []modality.ToolDefinition{{Type: "function"}}},
		"attached file":     {part: modality.ContentPart{Type: "file", File: &modality.FilePart{Data: "JVBERg=="}}},
		"attached document": {part: modality.ContentPart{Type: "document", Document: &modality.FilePart{Data: "JVBERg=="}}},
		"uploaded file":     {part: modality.ContentPart{Type: "file", File: &modality.FilePart{FileID: "file_1"}}, want: []string{filesBeta}},
		"uploaded document": {part: modality.ContentPart{Type: "document", Document: &modality.FilePart{FileID: "file_1"}}, want: []string{filesBeta}},
		"all":               {part: modality.ContentPart{Type: "file", File: &modality.FilePart{FileID: "file_1"}}, tools: computer, want: []string{filesBeta, computerUseBeta}},
	} {
		request := userRequest("Hello")
		request.Messages = append(request.Messages, modality.ChatMessage{Role: "user", Content: modality.NewPartContent(test.part)})
		request.Tools = test.tools
		if betas := requestBetas(request); !slices.Equal(betas, test.want) {
			t.Errorf("%s: betas = %v, want %v", name, betas, test.want)
		}
	}
}
