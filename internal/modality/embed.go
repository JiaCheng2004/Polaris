package modality

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"math"
)

type EmbedAdapter interface {
	Embed(ctx context.Context, req *EmbedRequest) (*EmbedResponse, error)
}

type EmbedRequest struct {
	Model          string          `json:"model"`
	Routing        *RoutingOptions `json:"routing,omitempty"`
	Input          EmbedInput      `json:"input"`
	Dimensions     *int            `json:"dimensions,omitempty"`
	EncodingFormat string          `json:"encoding_format,omitempty"`
	User           string          `json:"user,omitempty"`
}

type EmbedInput struct {
	Single *string
	Many   []string
}

func NewSingleEmbedInput(value string) EmbedInput {
	return EmbedInput{Single: &value}
}

func NewMultiEmbedInput(values ...string) EmbedInput {
	return EmbedInput{Many: append([]string(nil), values...)}
}

func (i EmbedInput) Values() []string {
	if i.Single != nil {
		return []string{*i.Single}
	}
	return append([]string(nil), i.Many...)
}

func (i EmbedInput) Empty() bool {
	if i.Single != nil {
		return len(bytes.TrimSpace([]byte(*i.Single))) == 0
	}
	return len(i.Many) == 0
}

func (i EmbedInput) MarshalJSON() ([]byte, error) {
	if i.Single != nil {
		return json.Marshal(*i.Single)
	}
	return json.Marshal(i.Many)
}

// UnmarshalJSONFrom reads a single text or a list of them.
func (i *EmbedInput) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	*i = EmbedInput{}
	if decoder.PeekKind() == '"' {
		return jsonv2.UnmarshalDecode(decoder, &i.Single)
	}
	return jsonv2.UnmarshalDecode(decoder, &i.Many)
}

type EmbedResponse struct {
	Object string      `json:"object"`
	Data   []Embedding `json:"data"`
	Model  string      `json:"model"`
	Usage  EmbedUsage  `json:"usage"`
}

type Embedding struct {
	Object    string          `json:"object"`
	Index     int             `json:"index"`
	Embedding EmbeddingValues `json:"embedding"`
}

// EmbeddingValues is a vector in one of the two encodings that clients can ask
// for: numbers, or base64 of their little-endian float32 representation.
type EmbeddingValues struct {
	Float32 []float32
	Base64  string
}

// NewEmbeddingValues encodes a vector as a request's encoding_format demands.
func NewEmbeddingValues(vector []float32, encodingFormat string) EmbeddingValues {
	if encodingFormat != "base64" {
		return EmbeddingValues{Float32: vector}
	}
	encoded := make([]byte, 0, 4*len(vector))
	for _, value := range vector {
		encoded = binary.LittleEndian.AppendUint32(encoded, math.Float32bits(value))
	}
	return EmbeddingValues{Base64: base64.StdEncoding.EncodeToString(encoded)}
}

func (v EmbeddingValues) MarshalJSON() ([]byte, error) {
	if v.Base64 != "" {
		return json.Marshal(v.Base64)
	}
	if v.Float32 == nil {
		return json.Marshal([]float32{})
	}
	return json.Marshal(v.Float32)
}

// UnmarshalJSONFrom reads a vector in either encoding.
func (v *EmbeddingValues) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	*v = EmbeddingValues{}
	if decoder.PeekKind() == '"' {
		return jsonv2.UnmarshalDecode(decoder, &v.Base64)
	}
	return jsonv2.UnmarshalDecode(decoder, &v.Float32)
}

type EmbedUsage struct {
	PromptTokens int              `json:"prompt_tokens"`
	TotalTokens  int              `json:"total_tokens"`
	Source       TokenCountSource `json:"source,omitempty"`
}

// Normalized is Usage.Normalized for embeddings.
func (u EmbedUsage) Normalized() EmbedUsage {
	if u.TotalTokens == 0 {
		u.TotalTokens = u.PromptTokens
	}
	if u.Source == "" {
		u.Source = sourceOfCounts(u.TotalTokens)
	}
	return u
}
