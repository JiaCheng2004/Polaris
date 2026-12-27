package openaicompat

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func translate(t *testing.T, request string, stream bool) (string, error) {
	t.Helper()
	var req modality.ChatRequest
	if err := json.Unmarshal([]byte(request), &req); err != nil {
		t.Fatal(err)
	}
	translated, err := NewChatRequest("Test", &req, "m", stream)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(translated)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded), nil
}

func TestNewChatRequest(t *testing.T) {
	t.Parallel()

	const empty = `{"model":"m","messages":[]`
	for name, tc := range map[string]struct{ request, want string }{
		"every parameter": {
			`{"messages":[],"temperature":0,"top_p":0.5,"max_tokens":9,"stop":["a"],"metadata":{"k":"v","user_id":"u1"},"response_format":{"type":"json_object"}}`,
			empty + `,"temperature":0,"top_p":0.5,"max_tokens":9,"response_format":{"type":"json_object"},"stop":["a"],"user":"u1"}`,
		},
		"tools": {
			`{"messages":[],"tools":[{"type":"function","function":{"name":"f"}},{"type":"function","function":{"name":"g","strict":true}}],"tool_choice":"required"}`,
			empty + `,"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{}}}},` +
				`{"type":"function","function":{"name":"g","parameters":{"type":"object","properties":{}},"strict":true}}],"tool_choice":"required"}`,
		},
		"reasoning effort": {
			`{"messages":[],"reasoning":{"effort":"xhigh"}}`,
			empty + `,"reasoning_effort":"xhigh"}`,
		},
		"reasoning budget": {
			`{"messages":[],"reasoning":{"budget_tokens":5000}}`,
			empty + `,"reasoning_effort":"medium"}`,
		},
		"tool round trip": {
			`{"messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"},"extra_content":{"google":{"thought_signature":"c2ln"}}}]},{"role":"tool","tool_call_id":"a","content":""}]}`,
			`{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","content":"","tool_call_id":"a"}]}`,
		},
		"content parts": {
			`{"messages":[{"role":"user","content":[
				{"type":"text","text":""},
				{"type":"image_url","image_url":{"url":"https://x/y.png","detail":"low"}},
				{"type":"input_audio","input_audio":{"data":"AA==","format":"wav"}},
				{"type":"file","file":{"file_id":"file-1","filename":"a.pdf","mime_type":"application/pdf"}},
				{"type":"document","document":{"data":"JVBERg==","mime_type":"application/pdf"}},
				{"type":"file","file":{"data":"JVBERg==","mime_type":"application/pdf","filename":"b.pdf"}},
				{"type":"file","file":{"data":"QQ==","mime_type":"text/plain"}},
				{"type":"file","file":{"data":"QQ==","mime_type":"text/plain","filename":"a.txt"}}]}]}`,
			`{"model":"m","messages":[{"role":"user","content":[` +
				`{"type":"text","text":""},` +
				`{"type":"image_url","image_url":{"url":"https://x/y.png","detail":"low"}},` +
				`{"type":"input_audio","input_audio":{"data":"AA==","format":"wav"}},` +
				`{"type":"file","file":{"file_id":"file-1"}},` +
				`{"type":"file","file":{"filename":"document.pdf","file_data":"data:application/pdf;base64,JVBERg=="}},` +
				`{"type":"file","file":{"filename":"b.pdf","file_data":"data:application/pdf;base64,JVBERg=="}},` +
				`{"type":"file","file":{"filename":"document","file_data":"data:text/plain;base64,QQ=="}},` +
				`{"type":"file","file":{"filename":"a.txt","file_data":"data:text/plain;base64,QQ=="}}]}]}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := translate(t, tc.request, false)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}

	got, err := translate(t, `{"messages":[]}`, true)
	if want := empty + `,"stream":true,"stream_options":{"include_usage":true}}`; err != nil || got != want {
		t.Errorf("streaming request = %s, %v, want %s", got, err, want)
	}
}

func TestNewChatRequestRefusesWhatItCannotExpress(t *testing.T) {
	t.Parallel()

	file := func(file string) string {
		return `{"messages":[{"role":"user","content":[{"type":"file","file":` + file + `}]}]}`
	}
	for name, tc := range map[string]struct{ request, code string }{
		"file by URL":         {file(`{"url":"https://x/a.pdf"}`), "unsupported_file_source"},
		"file without a type": {file(`{"data":"QQ=="}`), "missing_mime_type"},
		"file to be cited":    {file(`{"file_id":"file-1","citations":true}`), "citations_not_supported"},
		"no file":             {file(`null`), "invalid_file"},
		"hosted tool":         {`{"messages":[],"tools":[{"type":"hosted","hosted":{"name":"web_search"}}]}`, "hosted_tool_not_supported"},
		"empty hosted tool":   {`{"messages":[],"tools":[{"type":"hosted"}]}`, "hosted_tool_not_supported"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := translate(t, tc.request, false)
			wantError(t, err, http.StatusBadRequest, tc.code, apierror.ClassFinal)
		})
	}
}

// The gateway sends one request to several targets, so fitting it to a provider
// must not reach the original.
func TestNewChatRequestSharesNoStateWithItsSource(t *testing.T) {
	t.Parallel()

	source := &modality.ChatRequest{
		Stop:     []string{"stop"},
		Messages: []modality.ChatMessage{{Role: "assistant", ToolCalls: []modality.ToolCall{{ID: "original"}}}},
	}
	translated, err := NewChatRequest("Test", source, "m", false)
	if err != nil {
		t.Fatal(err)
	}
	translated.Messages[0].ToolCalls[0].ID = "changed"
	translated.Stop[0] = "changed"
	if source.Messages[0].ToolCalls[0].ID != "original" || source.Stop[0] != "stop" {
		t.Fatalf("source was changed: %#v", source)
	}
}
