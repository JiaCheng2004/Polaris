package qwen

import (
	"encoding/json"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
)

func TestStoredFilesAreReferencedAfterTheSystemMessage(t *testing.T) {
	t.Parallel()

	text := func(text string) *string { return &text }
	file := func(id string) openaicompat.ContentPart {
		return openaicompat.ContentPart{Type: "file", File: &openaicompat.File{FileID: id}}
	}
	request := &openaicompat.ChatRequest{
		ReasoningEffort: "high",
		Messages: []openaicompat.Message{
			{Role: "system", Content: openaicompat.Content{Text: text("You are a helpful assistant.")}},
			{Role: "user", Content: openaicompat.Content{Parts: []openaicompat.ContentPart{
				file("file-fe-one"), file("file-fe-two"), {Type: "text", Text: text("Compare the files.")},
			}}},
		},
	}
	adjustChatRequest(request)

	got, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"","messages":[` +
		`{"role":"system","content":"You are a helpful assistant."},` +
		`{"role":"system","content":"fileid://file-fe-one,fileid://file-fe-two"},` +
		`{"role":"user","content":[{"type":"text","text":"Compare the files."}]}]}`
	if string(got) != want {
		t.Errorf("request = %s\nwant      %s", got, want)
	}
}
