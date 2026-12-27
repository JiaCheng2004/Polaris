package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// EmbeddingRequest has the texts to turn into vectors.
type EmbeddingRequest struct {
	Model          string          `json:"model"`
	Routing        *RoutingOptions `json:"routing,omitempty"`
	Input          EmbeddingInput  `json:"input"`
	Dimensions     *int            `json:"dimensions,omitempty"`
	EncodingFormat string          `json:"encoding_format,omitempty"`
	User           string          `json:"user,omitempty"`
}

// EmbeddingInput is one text or several.
type EmbeddingInput struct {
	Single *string
	Many   []string
}

// Values returns the input normalized to a slice of strings.
func (input EmbeddingInput) Values() []string {
	if input.Single != nil {
		return []string{*input.Single}
	}
	return append([]string(nil), input.Many...)
}

// MarshalJSON marshals the value to its JSON wire form.
func (input EmbeddingInput) MarshalJSON() ([]byte, error) {
	if input.Single != nil {
		return json.Marshal(*input.Single)
	}
	return json.Marshal(input.Many)
}

// UnmarshalJSON unmarshals the value from its JSON wire form.
func (input *EmbeddingInput) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	switch {
	case bytes.Equal(trimmed, []byte("null")):
		input.Single = nil
		input.Many = nil
		return nil
	case len(trimmed) > 0 && trimmed[0] == '"':
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return err
		}
		input.Single = &value
		input.Many = nil
		return nil
	case len(trimmed) > 0 && trimmed[0] == '[':
		var values []string
		if err := json.Unmarshal(trimmed, &values); err != nil {
			return err
		}
		input.Single = nil
		input.Many = values
		return nil
	default:
		return json.Unmarshal(trimmed, &input.Many)
	}
}

// NewSingleEmbeddingInput constructs a new single embedding input.
func NewSingleEmbeddingInput(value string) EmbeddingInput {
	return EmbeddingInput{Single: &value}
}

// NewMultiEmbeddingInput constructs a new multi embedding input.
func NewMultiEmbeddingInput(values ...string) EmbeddingInput {
	return EmbeddingInput{Many: append([]string(nil), values...)}
}

// EmbeddingResponse has a vector for each text, in the same order.
type EmbeddingResponse struct {
	Object string          `json:"object"`
	Data   []EmbeddingData `json:"data"`
	Model  string          `json:"model"`
	Usage  EmbeddingUsage  `json:"usage"`
}

// EmbeddingData is the vector of the text at Index.
type EmbeddingData struct {
	Object    string          `json:"object"`
	Index     int             `json:"index"`
	Embedding EmbeddingValues `json:"embedding"`
}

// EmbeddingValues is a vector. It has Base64, the little-endian 32-bit
// floating-point numbers, only if the request asked for that encoding.
type EmbeddingValues struct {
	Float32 []float32
	Base64  string
}

// MarshalJSON marshals the value to its JSON wire form.
func (values EmbeddingValues) MarshalJSON() ([]byte, error) {
	if values.Base64 != "" {
		return json.Marshal(values.Base64)
	}
	if values.Float32 == nil {
		return json.Marshal([]float32{})
	}
	return json.Marshal(values.Float32)
}

// UnmarshalJSON unmarshals the value from its JSON wire form.
func (values *EmbeddingValues) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	switch {
	case bytes.Equal(trimmed, []byte("null")):
		values.Float32 = nil
		values.Base64 = ""
		return nil
	case len(trimmed) > 0 && trimmed[0] == '"':
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return err
		}
		values.Base64 = value
		values.Float32 = nil
		return nil
	default:
		var items []float32
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return err
		}
		values.Float32 = items
		values.Base64 = ""
		return nil
	}
}

// EmbeddingUsage has the token counts of a request for vectors.
type EmbeddingUsage struct {
	PromptTokens int    `json:"prompt_tokens"`
	TotalTokens  int    `json:"total_tokens"`
	Source       string `json:"source,omitempty"`
}

// CreateEmbedding creates an embedding.
func (c *Client) CreateEmbedding(ctx context.Context, req *EmbeddingRequest) (*EmbeddingResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}

	var response EmbeddingResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/embeddings", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}
