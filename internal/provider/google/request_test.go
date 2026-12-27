package google

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const latestModel = "gemini-4-neon"

func TestTranslateConversation(t *testing.T) {
	signed := call("a", "weather", `{"city":"SF","id":12345678901234567890}`)
	signed.ExtraContent = json.RawMessage(`{"google":{"thought_signature":"c2ln"}}`)
	payload, err := translateRequest(latestModel, &modality.ChatRequest{Messages: []modality.ChatMessage{
		{Role: "system", Content: modality.NewTextContent("Be brief.")},
		{Role: "system", Content: modality.NewTextContent(" ")},
		{Role: "system", Content: modality.NewPartContent(modality.ContentPart{Type: "text", Text: "Answer in French."})},
		user("Weather?"),
		{Role: "assistant", Content: modality.NewTextContent("Checking."), ToolCalls: []modality.ToolCall{signed, call("b", "time", "")}},
		{Role: "tool", ToolCallID: "a", Content: modality.NewTextContent(`{"error":"none"}`)},
		{Role: "tool", ToolCallID: "b", Name: "ignored", Content: modality.NewTextContent("noon")},
		{Role: "assistant", Content: modality.NewTextContent("")},
		{Role: "assistant", ToolCalls: []modality.ToolCall{call("c", "time", "{}"), call("d", "time", "{}")}},
		{Role: "tool", ToolCallID: "c", Content: modality.NewTextContent("1")},
		{Role: "tool", ToolCallID: "elsewhere", Name: "time", Content: modality.NewTextContent("2")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(payload)
	assertJSON(t, encoded, `{
		"systemInstruction":{"parts":[{"text":"Be brief."},{"text":"Answer in French."}]},
		"contents":[
			{"role":"user","parts":[{"text":"Weather?"}]},
			{"role":"model","parts":[
				{"text":"Checking."},
				{"thoughtSignature":"c2ln","functionCall":{"id":"a","name":"weather","args":{"city":"SF","id":12345678901234567890}}},
				{"functionCall":{"id":"b","name":"time","args":{}}}
			]},
			{"role":"user","parts":[
				{"functionResponse":{"id":"a","name":"weather","response":{"output":"{\"error\":\"none\"}"}}},
				{"functionResponse":{"id":"b","name":"time","response":{"output":"noon"}}}
			]},
			{"role":"model","parts":[
				{"thoughtSignature":"skip_thought_signature_validator","functionCall":{"id":"c","name":"time","args":{}}},
				{"functionCall":{"id":"d","name":"time","args":{}}}
			]},
			{"role":"user","parts":[
				{"functionResponse":{"id":"c","name":"time","response":{"output":"1"}}},
				{"functionResponse":{"id":"elsewhere","name":"time","response":{"output":"2"}}}
			]}
		]}`)
}

// Clients that shorten a conversation may cut it off right before a result.
func TestConversationMayBeginWithAFunctionResult(t *testing.T) {
	payload, err := translateRequest(latestModel, &modality.ChatRequest{Messages: []modality.ChatMessage{
		{Role: "tool", ToolCallID: "a", Name: "time", Content: modality.NewTextContent("noon")}, user("Thanks."),
	}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(payload)
	assertJSON(t, encoded, `{"contents":[
		{"role":"user","parts":[{"functionResponse":{"id":"a","name":"time","response":{"output":"noon"}}}]},
		{"role":"user","parts":[{"text":"Thanks."}]}
	]}`)
}

func TestTranslateSettingsAndTools(t *testing.T) {
	temperature, topP := 0.0, 0.5
	schema := json.RawMessage(`{"type":"object","properties":{"at":{"$ref":"#/$defs/time"}},"additionalProperties":false}`)
	payload, err := translateRequest(latestModel, &modality.ChatRequest{
		Messages:    []modality.ChatMessage{user("Hi")},
		Temperature: &temperature, TopP: &topP, MaxTokens: 9, Stop: []string{"END"},
		Tools: []modality.ToolDefinition{
			{Type: "function", Function: modality.FunctionDefinition{Name: "one", Description: "First", Parameters: schema}},
			{Type: "function", Function: modality.FunctionDefinition{Name: "two"}},
			{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "web_search"}},
			{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "url_context", Config: map[string]any{"setting": 3}}},
		},
		ToolChoice:     json.RawMessage(`{"type":"function","function":{"name":"one"}}`),
		ResponseFormat: &modality.ResponseFormat{Type: "json_schema", JSONSchema: &modality.JSONSchemaWrapper{Name: "answer", Schema: schema}},
		Reasoning:      &modality.ReasoningOptions{Effort: "low"},
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(payload)
	assertJSON(t, encoded, `{
		"contents":[{"role":"user","parts":[{"text":"Hi"}]}],
		"tools":[
			{"googleSearch":{}},
			{"urlContext":{"setting":3}},
			{"functionDeclarations":[
				{"name":"one","description":"First","parametersJsonSchema":`+string(schema)+`},
				{"name":"two"}
			]}
		],
		"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["one"]}},
		"generationConfig":{
			"temperature":0,"topP":0.5,"maxOutputTokens":9,"stopSequences":["END"],
			"responseMimeType":"application/json","responseJsonSchema":`+string(schema)+`,
			"thinkingConfig":{"thinkingLevel":"LOW"}
		}}`)
}

func TestToolChoice(t *testing.T) {
	function := modality.ToolDefinition{Type: "function", Function: modality.FunctionDefinition{Name: "one"}}
	strict := modality.ToolDefinition{Type: "function", Function: modality.FunctionDefinition{Name: "two", Strict: true}}
	hosted := modality.ToolDefinition{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "url_context"}}
	for _, test := range []struct {
		name, choice, mode string
		tools              []modality.ToolDefinition
		wantTools          int
	}{
		{"default", ``, "", []modality.ToolDefinition{function}, 1},
		{"auto", `"auto"`, "AUTO", []modality.ToolDefinition{function}, 1},
		{"required", `"required"`, "ANY", []modality.ToolDefinition{function}, 1},
		{"strict by default", ``, "VALIDATED", []modality.ToolDefinition{function, strict}, 1},
		{"strict auto", `"auto"`, "VALIDATED", []modality.ToolDefinition{function, strict}, 1},
		{"strict required", `"required"`, "ANY", []modality.ToolDefinition{function, strict}, 1},
		{"strict none", `"none"`, "NONE", []modality.ToolDefinition{function, strict}, 1},
		{"none also excludes hosted tools", `"none"`, "NONE", []modality.ToolDefinition{function, hosted}, 1},
		{"no mode without functions", `"auto"`, "", []modality.ToolDefinition{hosted}, 1},
		{"no tools at all", `"none"`, "", nil, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload, err := translateRequest(latestModel, &modality.ChatRequest{
				Messages: []modality.ChatMessage{user("Hi")}, Tools: test.tools, ToolChoice: json.RawMessage(test.choice),
			})
			if err != nil {
				t.Fatal(err)
			}
			mode := ""
			if payload.ToolConfig != nil {
				mode = payload.ToolConfig.FunctionCalling.Mode
			}
			if mode != test.mode || len(payload.Tools) != test.wantTools {
				t.Errorf("mode = %q with %d tools, want %q with %d", mode, len(payload.Tools), test.mode, test.wantTools)
			}
		})
	}
}

func TestThinking(t *testing.T) {
	for _, test := range []struct {
		name, model string
		options     *modality.ReasoningOptions
		want        *thinkingConfig
	}{
		{"nothing asked", latestModel, nil, nil},
		{"left to the model", latestModel, &modality.ReasoningOptions{}, nil},
		{"level", "gemini-3.8-flash", &modality.ReasoningOptions{Effort: "high"}, &thinkingConfig{Level: "HIGH"}},
		{"most of all", latestModel, &modality.ReasoningOptions{Effort: "max"}, &thinkingConfig{Level: "XHIGH"}},
		{"more than the model knows", "gemini-4-carbon", &modality.ReasoningOptions{Effort: "xhigh"}, &thinkingConfig{Level: "HIGH"}},
		{"less than the model knows", latestModel, &modality.ReasoningOptions{Effort: "minimal"}, &thinkingConfig{Level: "LOW"}},
		{"least of all", "gemini-3.6-flash", &modality.ReasoningOptions{Effort: "minimal"}, &thinkingConfig{Level: "MINIMAL"}},
		{"between two levels", "gemini-3-pro-preview", &modality.ReasoningOptions{Effort: "medium"}, &thinkingConfig{Level: "LOW"}},
		{"unknown model", "gemini-next", &modality.ReasoningOptions{Effort: "max"}, &thinkingConfig{Level: "HIGH"}},
		{"budget for a model with levels", latestModel, &modality.ReasoningOptions{BudgetTokens: 2000}, &thinkingConfig{Budget: new(2000)}},
		{"never both", latestModel, &modality.ReasoningOptions{Effort: "low", BudgetTokens: 2000}, &thinkingConfig{Level: "LOW"}},
		{"derived budget", "gemini-2.5-flash-lite", &modality.ReasoningOptions{Effort: "medium"}, &thinkingConfig{Budget: new(4096)}},
		{"derived budget within the limits", "gemini-2.5-flash-lite", &modality.ReasoningOptions{Effort: "max"}, &thinkingConfig{Budget: new(24576)}},
		{"explicit budget wins", "gemini-2.5-flash-lite", &modality.ReasoningOptions{Effort: "low", BudgetTokens: 600}, &thinkingConfig{Budget: new(600)}},
		{"none", "gemini-2.5-flash-lite", &modality.ReasoningOptions{Effort: "none"}, &thinkingConfig{Budget: new(0)}},
	} {
		got, err := newThinkingConfig(test.model, test.options)
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: got %+v, %v, want %+v", test.name, got, err, test.want)
		}
	}
	if encoded, _ := json.Marshal(thinkingConfig{Budget: new(0)}); string(encoded) != `{"thinkingBudget":0}` {
		t.Errorf("no thinking is %s", encoded)
	}
	_, err := translateRequest(latestModel, &modality.ChatRequest{Messages: []modality.ChatMessage{user("Hi")}, Reasoning: &modality.ReasoningOptions{Disabled: true, Effort: "high"}})
	if refusal := apierror.From(err); refusal.Code != "disabled_reasoning_not_supported" || refusal.Param != "reasoning" {
		t.Errorf("a model that always thinks: %v", err)
	}
}

func TestOlderModelsGetNoStandInSignature(t *testing.T) {
	payload, err := translateRequest("gemini-2.5-flash-lite", &modality.ChatRequest{Messages: []modality.ChatMessage{
		{Role: "assistant", ToolCalls: []modality.ToolCall{call("a", "time", "{}")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if signature := payload.Contents[0].Parts[0].ThoughtSignature; signature != "" {
		t.Errorf("signature = %q", signature)
	}
}

func TestTranslateMedia(t *testing.T) {
	const pixel = "iVBORw0KGgo="
	content := modality.NewPartContent(
		modality.ContentPart{Type: "text", Text: "Compare"},
		modality.ContentPart{Type: "text"},
		modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "https://example.com/a.PNG?signature=x.y"}},
		modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "https://example.com/photo"}},
		modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "data:image/webp;base64,AQID"}},
		modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "data:;base64," + pixel}},
		modality.ContentPart{Type: "input_audio", InputAudio: &modality.InputAudioPart{Data: "AQID", Format: "MP3"}},
		modality.ContentPart{Type: "file", File: &modality.FilePart{FileID: "https://files.example/v1beta/files/abc", MimeType: "video/mp4"}},
		modality.ContentPart{Type: "document", Document: &modality.FilePart{URL: "https://example.com/paper.pdf"}},
		modality.ContentPart{Type: "document", Document: &modality.FilePart{Data: "AQID", Filename: "paper.pdf"}},
	)
	parts, err := translateParts(content)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(parts)
	assertJSON(t, encoded, `[
		{"text":"Compare"},
		{"fileData":{"mimeType":"image/png","fileUri":"https://example.com/a.PNG?signature=x.y"}},
		{"fileData":{"fileUri":"https://example.com/photo"}},
		{"inlineData":{"mimeType":"image/webp","data":"AQID"}},
		{"inlineData":{"mimeType":"image/png","data":"`+pixel+`"}},
		{"inlineData":{"mimeType":"audio/mpeg","data":"AQID"}},
		{"fileData":{"mimeType":"video/mp4","fileUri":"https://files.example/v1beta/files/abc"}},
		{"fileData":{"mimeType":"application/pdf","fileUri":"https://example.com/paper.pdf"}},
		{"inlineData":{"mimeType":"application/pdf","data":"AQID"}}
	]`)
}

func TestRefusedRequests(t *testing.T) {
	message := func(part modality.ContentPart) modality.ChatRequest {
		return modality.ChatRequest{Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewPartContent(part)}}}
	}
	for want, req := range map[string]modality.ChatRequest{
		"invalid_role":              {Messages: []modality.ChatMessage{{Role: "narrator"}}},
		"missing_tool_name":         {Messages: []modality.ChatMessage{{Role: "tool", ToolCallID: "x", Content: modality.NewTextContent("1")}}},
		"invalid_tool_choice":       {ToolChoice: json.RawMessage(`"sometimes"`)},
		"hosted_tool_not_supported": {Tools: []modality.ToolDefinition{{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "file_search"}}}}, // its stores belong to the operator
		"missing_json_schema":       {ResponseFormat: &modality.ResponseFormat{Type: "json_schema"}},
		"invalid_system_content":    {Messages: []modality.ChatMessage{{Role: "system", Content: modality.NewPartContent(modality.ContentPart{Type: "image_url"})}}},
		"invalid_content_part":      message(modality.ContentPart{Type: "image_url"}),
		"invalid_image_data_uri":    message(modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "data:image/png;base64,@"}}),
		"unsupported_image_format":  message(modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "data:text/plain,hello"}}),
		"unsupported_audio_format":  message(modality.ContentPart{Type: "input_audio", InputAudio: &modality.InputAudioPart{Data: "AQID", Format: "midi"}}),
		"invalid_file":              message(modality.ContentPart{Type: "file", File: &modality.FilePart{}}),
		"citations_not_supported":   message(modality.ContentPart{Type: "file", File: &modality.FilePart{Data: "AQID", MimeType: "application/pdf", Citations: new(true)}}),
		"missing_mime_type":         message(modality.ContentPart{Type: "file", File: &modality.FilePart{Data: "AQID", Filename: "notes"}}),
	} {
		if _, err := translateRequest(latestModel, &req); codeOf(err) != want {
			t.Errorf("error = %v, want code %s", err, want)
		}
	}
}
