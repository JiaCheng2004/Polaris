package openai

import (
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
)

// ChatAdapter adds what only OpenAI offers to the shared chat adapter: native
// Responses requests and exact token counts.
type ChatAdapter struct {
	*openaicompat.ChatAdapter
	client *Client
	model  string
}

func NewChatAdapter(client *Client, model string) *ChatAdapter {
	return &ChatAdapter{ChatAdapter: openaicompat.NewChatAdapter(client, model), client: client, model: model}
}

// adjustChatRequest moves the output limit to the member that replaced
// max_tokens, which OpenAI's reasoning models refuse.
func adjustChatRequest(request *openaicompat.ChatRequest) {
	request.MaxCompletionTokens, request.MaxTokens = request.MaxTokens, 0
}
