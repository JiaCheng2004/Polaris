package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// TokenCountRequest is the conversation to count. It has either Messages or
// Input.
type TokenCountRequest struct {
	Model    string          `json:"model"`
	Routing  *RoutingOptions `json:"routing,omitempty"`
	Messages []ChatMessage   `json:"messages,omitempty"`
	// Input is that of a [ResponsesRequest].
	Input json.RawMessage  `json:"input,omitempty"`
	Tools []ToolDefinition `json:"tools,omitempty"`
	// RequestedInterface is chat, responses, or messages, the format in which the
	// conversation will be sent. It does not change the count.
	RequestedInterface string `json:"requested_interface,omitempty"`
	MaxOutputTokens    int    `json:"max_output_tokens,omitempty"`
}

// TokenCountResponse is the size of a conversation.
type TokenCountResponse struct {
	Model       string `json:"model"`
	InputTokens int    `json:"input_tokens"`
	// OutputTokensEstimate is the most tokens that the answer can have.
	OutputTokensEstimate int      `json:"output_tokens_estimate"`
	Source               string   `json:"source"`          // provider_reported, estimated
	Notes                []string `json:"notes,omitempty"` // why the numbers are not exact
}

// CountTokens counts tokens.
func (c *Client) CountTokens(ctx context.Context, req *TokenCountRequest) (*TokenCountResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}

	var response TokenCountResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/tokens/count", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}
