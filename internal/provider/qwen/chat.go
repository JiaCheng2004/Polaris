package qwen

import (
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
)

func NewChatAdapter(client *Client, model string) *openaicompat.ChatAdapter {
	return openaicompat.NewChatAdapter(client, model)
}

func adjustChatRequest(request *openaicompat.ChatRequest) {
	// Model Studio controls thinking through members of its own.
	request.ReasoningEffort = ""
	request.Messages = referenceStoredFiles(request.Messages)
}

// referenceStoredFiles replaces the parts that name an uploaded file by the
// system message in which Model Studio looks for them.
func referenceStoredFiles(messages []openaicompat.Message) []openaicompat.Message {
	var references []string
	for index := range messages {
		content := &messages[index].Content
		content.Parts = slices.DeleteFunc(content.Parts, func(part openaicompat.ContentPart) bool {
			if part.File == nil || part.File.FileID == "" {
				return false
			}
			references = append(references, "fileid://"+part.File.FileID)
			return true
		})
	}
	if len(references) == 0 {
		return messages
	}
	text := strings.Join(references, ",")
	reference := openaicompat.Message{Role: "system", Content: openaicompat.Content{Text: &text}}
	// The documented order is the role-setting system message, then the files.
	position := 0
	if len(messages) > 0 && messages[0].Role == "system" {
		position = 1
	}
	return slices.Insert(messages, position, reference)
}
