package modality

import (
	"context"
)

type TokenCountSource string

const (
	TokenCountSourceProviderReported TokenCountSource = "provider_reported"
	TokenCountSourceEstimated        TokenCountSource = "estimated"
	TokenCountSourceUnavailable      TokenCountSource = "unavailable"
)

type TokenCountResponse struct {
	Model                string           `json:"model"`
	InputTokens          int              `json:"input_tokens"`
	OutputTokensEstimate int              `json:"output_tokens_estimate"`
	Source               TokenCountSource `json:"source"`
	Notes                []string         `json:"notes,omitempty"`
}

type TokenCountResult struct {
	InputTokens int              `json:"input_tokens"`
	Source      TokenCountSource `json:"source"`
	Notes       []string         `json:"notes,omitempty"`
}

type ConversationTokenCounter interface {
	CountTokens(ctx context.Context, req *ChatRequest) (*TokenCountResult, error)
}
