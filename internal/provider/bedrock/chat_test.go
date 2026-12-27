package bedrock

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const testModel = "bedrock/amazon.nova-2-lite-v1:0"

// connectTo returns a client whose requests the handler answers.
func connectTo(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewClient(config.ProviderConfig{
		BaseURL: server.URL, Location: "us-east-1",
		AccessKeyID: "AKIAEXAMPLE", AccessKeySecret: "secret", SessionToken: "token", Timeout: 5 * time.Second,
	})
}

func wantError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var apiErr *apierror.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != status || apiErr.Code != code {
		t.Fatalf("error = %#v, want %d %s", err, status, code)
	}
}

func TestComplete(t *testing.T) {
	client := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		// The colon of a versioned model name stays as it is on the wire.
		if r.URL.EscapedPath() != "/model/amazon.nova-2-lite-v1:0/converse" {
			t.Errorf("path = %s", r.URL.EscapedPath())
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/") || r.Header.Get("X-Amz-Security-Token") != "token" {
			t.Errorf("request is not signed: %v", r.Header)
		}
		_, _ = io.WriteString(w, `{
			"output":{"message":{"role":"assistant","content":[
				{"text":"hel"},{"reasoningContent":{"reasoningText":{"text":"private"}}},{"text":"lo"},
				{"toolUse":{"toolUseId":"a","name":"lookup","input":{"id":9007199254740993}}},
				{"toolUse":{"toolUseId":"b","name":"now","input":{}}}
			]}},
			"stopReason":"tool_use",
			"usage":{"inputTokens":11,"outputTokens":7,"totalTokens":25,"cacheReadInputTokens":4,"cacheWriteInputTokens":3}
		}`)
	})
	response, err := NewChatAdapter(client, testModel, nil).Complete(context.Background(), &modality.ChatRequest{
		Model: testModel, Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewTextContent("hi")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Model != testModel || response.ID != "" || response.Created == 0 {
		t.Errorf("response = %+v", response)
	}
	choice := response.Choices[0]
	if text := choice.Message.Content.Text; text == nil || *text != "hello" || choice.FinishReason != "tool_calls" {
		t.Errorf("choice = %+v", choice)
	}
	if calls := choice.Message.ToolCalls; len(calls) != 2 || calls[0].ID != "a" || calls[0].Function.Arguments != `{"id":9007199254740993}` || calls[1].Function.Arguments != `{}` {
		t.Errorf("tool calls = %+v", calls)
	}
	want := modality.Usage{PromptTokens: 18, CompletionTokens: 7, TotalTokens: 25, CachedInputTokens: 4, CacheWrite5mTokens: 3, Source: modality.TokenCountSourceProviderReported}
	if response.Usage != want {
		t.Errorf("usage = %+v, want %+v", response.Usage, want)
	}
}

func TestCompleteWithoutContent(t *testing.T) {
	client := connectTo(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"output":{"message":{"role":"assistant","content":[]}},"stopReason":"guardrail_intervened","usage":{}}`)
	})
	response, err := NewChatAdapter(client, testModel, nil).Complete(context.Background(), &modality.ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if choice := response.Choices[0]; choice.FinishReason != "content_filter" || choice.Message.Content.Text != nil {
		t.Errorf("choice = %+v", choice)
	}
}

func TestCompleteRefusesMalformedResponses(t *testing.T) {
	for name, body := range map[string]string{
		"no message":     `{"stopReason":"end_turn"}`,
		"no stop reason": `{"output":{"message":{"role":"assistant"}}}`,
		"negative usage": `{"output":{"message":{"role":"assistant"}},"stopReason":"end_turn","usage":{"outputTokens":-1}}`,
		"nameless call":  `{"output":{"message":{"role":"assistant","content":[{"toolUse":{"toolUseId":"a"}}]}},"stopReason":"tool_use"}`,
		"not JSON":       `<html>`,
	} {
		t.Run(name, func(t *testing.T) {
			client := connectTo(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
			_, err := NewChatAdapter(client, testModel, nil).Complete(context.Background(), &modality.ChatRequest{})
			wantError(t, err, http.StatusBadGateway, "provider_invalid_response")
		})
	}
}

func TestErrorResponses(t *testing.T) {
	for name, test := range map[string]struct {
		status     int
		kind, body string
		wantStatus int
		wantCode   string
	}{
		"validation":        {400, "ValidationException:http://internal.amazon.com/coral/", `{"message":"The provided model identifier is invalid."}`, 400, "validationexception"},
		"throttling":        {429, "ThrottlingException", `{"message":"Too many requests"}`, 429, "throttlingexception"},
		"expired signature": {403, "", `{"message":"Signature expired"}`, 502, "provider_auth_failed"},
		"unknown model":     {404, "", `{"__type":"ResourceNotFoundException"}`, 502, "provider_model_unavailable"},
		"not JSON":          {503, "", `<html>`, 502, "provider_server_error"},
	} {
		t.Run(name, func(t *testing.T) {
			client := connectTo(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Amzn-Errortype", test.kind)
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			})
			_, err := NewChatAdapter(client, testModel, nil).Complete(context.Background(), &modality.ChatRequest{})
			wantError(t, err, test.wantStatus, test.wantCode)
		})
	}
}

func TestTranslateConversation(t *testing.T) {
	temperature := 0.0
	call := func(id, name, arguments string) modality.ToolCall {
		return modality.ToolCall{ID: id, Type: "function", Function: modality.ToolCallFunction{Name: name, Arguments: arguments}}
	}
	text := func(role, content string) modality.ChatMessage {
		return modality.ChatMessage{Role: role, Content: modality.NewTextContent(content)}
	}
	result := func(id, content string) modality.ChatMessage {
		return modality.ChatMessage{Role: "tool", ToolCallID: id, Content: modality.NewTextContent(content)}
	}
	got := translated(t, &modality.ChatRequest{
		MaxTokens: 100, Temperature: &temperature, Stop: []string{"END"},
		Messages: []modality.ChatMessage{
			text("system", "Be brief."),
			text("system", "Answer in French."),
			text("system", " "),
			text("user", "one"),
			{Role: "user", Content: modality.NewPartContent(
				modality.ContentPart{Type: "text", Text: "two"},
				modality.ContentPart{Type: "text", Text: "\n"},
				modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: "data:image/jpg;base64,ZmFrZQ=="}},
			)},
			{Role: "assistant", ToolCalls: []modality.ToolCall{call("a", "lookup", `{"id":9007199254740993}`), call("functions.now:0", "now", ""), call("c", "now", "not JSON")}},
			result("a", `{"id":9007199254740993}`),
			result("functions.now:0", ""),
			result("c", "[1]"),
			text("assistant", ""),
			text("user", "thanks"),
		},
		Tools: []modality.ToolDefinition{
			{Type: "function", Function: modality.FunctionDefinition{Name: "lookup", Description: "Finds.", Parameters: json.RawMessage(`{"properties":{"id":{"type":"integer"}}}`)}},
			{Type: "function", Function: modality.FunctionDefinition{Name: "now"}},
		},
	})
	const want = `{"messages":[` +
		`{"role":"user","content":[{"text":"one"},{"text":"two"},{"image":{"format":"jpeg","source":{"bytes":"ZmFrZQ=="}}}]},` +
		`{"role":"assistant","content":[` +
		`{"toolUse":{"toolUseId":"a","name":"lookup","input":{"id":9007199254740993}}},` +
		`{"toolUse":{"toolUseId":"call_46735f3562ed61a2cf3fac45","name":"now","input":{}}},` +
		`{"toolUse":{"toolUseId":"c","name":"now","input":{"_raw_arguments":"not JSON"}}}]},` +
		`{"role":"user","content":[` +
		`{"toolResult":{"toolUseId":"a","content":[{"json":{"id":9007199254740993}}]}},` +
		`{"toolResult":{"toolUseId":"call_46735f3562ed61a2cf3fac45","content":[{"json":{}}]}},` +
		`{"toolResult":{"toolUseId":"c","content":[{"text":"[1]"}]}},{"text":"thanks"}]}],` +
		`"system":[{"text":"Be brief."},{"text":"Answer in French."}],` +
		`"inferenceConfig":{"maxTokens":100,"temperature":0,"stopSequences":["END"]},` +
		`"toolConfig":{"tools":[` +
		`{"toolSpec":{"name":"lookup","description":"Finds.","inputSchema":{"json":{"properties":{"id":{"type":"integer"}},"type":"object"}}}},` +
		`{"toolSpec":{"name":"now","inputSchema":{"json":{"type":"object","properties":{}}}}}]}}`
	if got != want {
		t.Errorf("request =\n%s\nwant\n%s", got, want)
	}
}

func TestTranslateToolChoice(t *testing.T) {
	tools := []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "now"}}}
	for choice, want := range map[string]string{
		"":           `"toolConfig":{"tools":[{"toolSpec":{"name":"now","inputSchema":{"json":{"type":"object","properties":{}}}}}]}`,
		`"auto"`:     `"toolChoice":{"auto":{}}`,
		`"required"`: `"toolChoice":{"any":{}}`,
		`{"type":"function","function":{"name":"now"}}`: `"toolChoice":{"tool":{"name":"now"}}`,
	} {
		if got := translated(t, &modality.ChatRequest{Tools: tools, ToolChoice: json.RawMessage(choice)}); !strings.Contains(got, want) {
			t.Errorf("%s: request = %s, want %s", choice, got, want)
		}
	}
	if got := translated(t, &modality.ChatRequest{Tools: tools, ToolChoice: json.RawMessage(`"none"`)}); got != `{}` {
		t.Errorf("none: request = %s, want no tools", got)
	}
	if got := translated(t, &modality.ChatRequest{ToolChoice: json.RawMessage(`"auto"`)}); got != `{}` {
		t.Errorf("no tools: request = %s, want no tool settings", got)
	}
}

func TestTranslateSchemas(t *testing.T) {
	got := translated(t, &modality.ChatRequest{
		Tools: []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "now", Strict: true}}},
		ResponseFormat: &modality.ResponseFormat{Type: "json_schema", JSONSchema: &modality.JSONSchemaWrapper{
			Name: "answer", Description: "What to say", Schema: json.RawMessage(`{"type":"object"}`), Strict: true,
		}},
	})
	const want = `{"toolConfig":{"tools":[{"toolSpec":{"name":"now","inputSchema":{"json":{"type":"object","properties":{}}},"strict":true}}]},` +
		`"outputConfig":{"textFormat":{"type":"json_schema","structure":{"jsonSchema":{"schema":"{\"type\":\"object\"}","name":"answer","description":"What to say"}}}}}`
	if got != want {
		t.Errorf("request =\n%s\nwant\n%s", got, want)
	}
	if got := translated(t, &modality.ChatRequest{ResponseFormat: &modality.ResponseFormat{Type: "text"}}); got != `{}` {
		t.Errorf("text format: request = %s, want nothing", got)
	}
}

func TestTranslateRefusesWhatTheAPICannotExpress(t *testing.T) {
	now := []modality.ToolDefinition{{Type: "function", Function: modality.FunctionDefinition{Name: "now"}}}
	withPart := func(part modality.ContentPart) *modality.ChatRequest {
		return &modality.ChatRequest{Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewPartContent(part)}}}
	}
	withImage := func(location string) *modality.ChatRequest {
		return withPart(modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: location}})
	}
	for name, test := range map[string]struct {
		request *modality.ChatRequest
		code    string
	}{
		"response format": {&modality.ChatRequest{ResponseFormat: &modality.ResponseFormat{Type: "json_object"}}, "response_format_not_supported"},
		"missing schema":  {&modality.ChatRequest{ResponseFormat: &modality.ResponseFormat{Type: "json_schema", JSONSchema: &modality.JSONSchemaWrapper{}}}, "response_format_not_supported"},
		"reasoning":       {&modality.ChatRequest{Reasoning: &modality.ReasoningOptions{Effort: "low"}}, "reasoning_not_supported"},
		"hosted tool":     {&modality.ChatRequest{Tools: []modality.ToolDefinition{{Type: "hosted", Hosted: &modality.HostedToolSpec{Name: "web_search"}}}}, "hosted_tool_not_supported"},
		"tool choice":     {&modality.ChatRequest{Tools: now, ToolChoice: json.RawMessage(`"maybe"`)}, "invalid_tool_choice"},
		"no more calls": {&modality.ChatRequest{Tools: now, ToolChoice: json.RawMessage(`"none"`), Messages: []modality.ChatMessage{
			{Role: "assistant", ToolCalls: []modality.ToolCall{{ID: "a", Function: modality.ToolCallFunction{Name: "now"}}}},
			{Role: "tool", ToolCallID: "a"},
		}}, "tool_choice_not_supported"},
		"role":             {&modality.ChatRequest{Messages: []modality.ChatMessage{{Role: "critic"}}}, "invalid_role"},
		"audio":            {withPart(modality.ContentPart{Type: "input_audio"}), "invalid_content_part"},
		"image without":    {withPart(modality.ContentPart{Type: "image_url"}), "invalid_image"},
		"image reference":  {withImage("file-123"), "invalid_image"},
		"malformed image":  {withImage("data:image/png;base64,***"), "invalid_image_data_uri"},
		"image format":     {withImage("data:image/tiff;base64,ZmFrZQ=="), "unsupported_image_format"},
		"image in S3":      {withImage("s3://bucket/key.png"), "invalid_image"},
		"oversized image":  {withImage("data:image/png;base64," + strings.Repeat("AAAA", int(maxImageBytes)/3+2)), "media_too_large"},
		"image in a reply": {&modality.ChatRequest{Messages: []modality.ChatMessage{{Role: "tool", Content: modality.NewPartContent(modality.ContentPart{Type: "image_url"})}}}, "invalid_system_content"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewChatAdapter(nil, testModel, nil).translateRequest(context.Background(), test.request)
			wantError(t, err, http.StatusBadRequest, test.code)
		})
	}
}

func TestTranslateImageLocations(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		_, _ = io.WriteString(w, "fake")
	}))
	defer server.Close()
	adapter := NewChatAdapter(nil, testModel, server.Client())
	for location, want := range map[string]string{
		"data:image/JPG;base64,ZmFrZQ==":   `{"format":"jpeg","source":{"bytes":"ZmFrZQ=="}}`,
		"data:image/gif;base64,ZmFrZQ==":   `{"format":"gif","source":{"bytes":"ZmFrZQ=="}}`,
		" " + server.URL + "/photo.webp\n": `{"format":"webp","source":{"bytes":"ZmFrZQ=="}}`,
	} {
		payload, err := adapter.translateRequest(context.Background(), &modality.ChatRequest{Messages: []modality.ChatMessage{{
			Role: "user", Content: modality.NewPartContent(modality.ContentPart{Type: "image_url", ImageURL: &modality.ImageURLPart{URL: location}}),
		}}})
		if err != nil {
			t.Fatalf("%s: %v", location, err)
		}
		if got, _ := json.Marshal(payload.Messages[0].Content[0].Image); string(got) != want {
			t.Errorf("%s: image = %s, want %s", location, got, want)
		}
	}
}

func translated(t *testing.T, req *modality.ChatRequest) string {
	t.Helper()
	payload, err := NewChatAdapter(nil, testModel, nil).translateRequest(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
