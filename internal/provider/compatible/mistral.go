package compatible

import (
	"crypto/sha256"
	"regexp"

	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
)

func adjustMistralRequest(request *openaicompat.ChatRequest) {
	// Mistral refuses members it does not know, and streams usage unasked.
	request.StreamOptions, request.User = nil, ""

	for index := range request.Messages {
		message := &request.Messages[index]
		message.ToolCallID = mistralCallID(message.ToolCallID)
		for position := range message.ToolCalls {
			message.ToolCalls[position].ID = mistralCallID(message.ToolCalls[position].ID)
		}
	}
}

var mistralCallIDFormat = regexp.MustCompile(`^[a-zA-Z0-9]{9}$`)

// mistralCallID translates the ID of a tool call that another provider made
// earlier in the conversation. Mistral accepts only its own nine-character form.
func mistralCallID(id string) string {
	if id == "" || mistralCallIDFormat.MatchString(id) {
		return id
	}
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	digest := sha256.Sum256([]byte(id))
	translated := make([]byte, 9)
	for index := range translated {
		translated[index] = alphabet[int(digest[index])%len(alphabet)]
	}
	return string(translated)
}
