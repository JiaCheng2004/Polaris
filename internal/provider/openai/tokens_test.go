package openai

import (
	"net/http"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestCountTokensSendsWhatTheModelWouldRead(t *testing.T) {
	t.Parallel()

	client, request := newRecordingClient(t, reply(http.StatusOK, "application/json", `{"object":"response.input_tokens","input_tokens":42}`))
	result, err := NewChatAdapter(client, "openai/gpt-5.4-mini").CountTokens(t.Context(), chatRequest(t, `{
		"max_tokens": 9, "temperature": 0.5, "tool_choice": {"type":"function","function":{"name":"f"}},
		"tools": [{"type":"function","function":{"name":"f","description":"d"}}],
		"response_format": {"type":"json_schema","json_schema":{"name":"s","schema":{"type":"object"},"strict":true}},
		"messages": [
			{"role":"system","content":"be brief"},
			{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"https://x/y.png"}},{"type":"file","file":{"file_id":"file-1"}}]},
			{"role":"assistant","content":"calling","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"a","content":"done"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.InputTokens != 42 || result.Source != modality.TokenCountSourceProviderReported {
		t.Errorf("result = %#v", result)
	}
	if request.path != "/v1/responses/input_tokens" {
		t.Errorf("path = %s", request.path)
	}
	want := `{"model":"gpt-5.4-mini","input":[` +
		`{"content":"be brief","role":"system"},` +
		`{"content":[{"text":"look","type":"input_text"},{"detail":"auto","image_url":"https://x/y.png","type":"input_image"},{"file_id":"file-1","type":"input_file"}],"role":"user"},` +
		`{"content":"calling","phase":"commentary","role":"assistant"},` +
		`{"arguments":"{}","call_id":"a","name":"f","type":"function_call"},` +
		`{"call_id":"a","output":"done","type":"function_call_output"}],` +
		`"tools":[{"description":"d","name":"f","parameters":{"type":"object","properties":{}},"strict":false,"type":"function"}],` +
		`"tool_choice":{"name":"f","type":"function"},` +
		`"text":{"format":{"name":"s","schema":{"type":"object"},"strict":true,"type":"json_schema"}}}`
	if string(request.body) != want {
		t.Errorf("body = %s\nwant   %s", request.body, want)
	}
}

func TestCountTokensFailsRatherThanGuesses(t *testing.T) {
	t.Parallel()

	client, _ := newRecordingClient(t, reply(http.StatusOK, "application/json", `{"object":"response.input_tokens"}`))
	adapter := NewChatAdapter(client, "openai/gpt-6.2-sol")
	_, err := adapter.CountTokens(t.Context(), chatRequest(t, `{"messages":[{"role":"user","content":"hi"}]}`))
	wantCode(t, err, http.StatusBadGateway, "provider_invalid_response")

	_, err = adapter.CountTokens(t.Context(), chatRequest(t, `{"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AA==","format":"aiff"}}]}]}`))
	wantCode(t, err, http.StatusBadRequest, "unsupported_audio_format")
}
