package modality

import "context"

type VoiceAdapter interface {
	TextToSpeech(ctx context.Context, req *TTSRequest) (*AudioResponse, error)
	SpeechToText(ctx context.Context, req *STTRequest) (*TranscriptResponse, error)
}

type TTSRequest struct {
	Model          string          `json:"model"`
	Routing        *RoutingOptions `json:"routing,omitempty"`
	Input          string          `json:"input"`
	Voice          string          `json:"voice"`
	ResponseFormat string          `json:"response_format,omitempty"`
	Speed          *float64        `json:"speed,omitempty"`
}

type STTRequest struct {
	Model          string          `json:"model"`
	Routing        *RoutingOptions `json:"routing,omitempty"`
	File           []byte          `json:"-"`
	Filename       string          `json:"-"`
	ContentType    string          `json:"-"`
	Language       string          `form:"language" json:"language,omitempty"`
	ResponseFormat string          `form:"response_format" json:"response_format,omitempty"`
	Temperature    *float64        `form:"temperature" json:"temperature,omitempty"`
}

type AudioResponse struct {
	Data        []byte
	ContentType string
}

// TranscriptResponse is what was said in a recording. Whatever format a request asks
// for, an adapter returns the text and, for captions, the segments with their times.
type TranscriptResponse struct {
	Text     string              `json:"text"`
	Language string              `json:"language,omitempty"`
	Duration float64             `json:"duration,omitempty"` // in seconds
	Segments []TranscriptSegment `json:"segments,omitempty"`
	Usage    *TranscriptUsage    `json:"usage,omitempty"`
}

type TranscriptSegment struct {
	ID    int     `json:"id"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

// TranscriptUsage is what a provider charges for a transcript: the length of the
// recording, or tokens.
type TranscriptUsage struct {
	Type    string  `json:"type"` // TranscriptUsageDuration or TranscriptUsageTokens
	Seconds float64 `json:"seconds,omitempty"`
	*TranscriptTokens
}

const (
	TranscriptUsageDuration = "duration"
	TranscriptUsageTokens   = "tokens"
)

type TranscriptTokens struct {
	InputTokens       int                   `json:"input_tokens"`
	InputTokenDetails TranscriptInputTokens `json:"input_token_details"`
	OutputTokens      int                   `json:"output_tokens"`
	TotalTokens       int                   `json:"total_tokens"`
}

type TranscriptInputTokens struct {
	TextTokens  int `json:"text_tokens"`
	AudioTokens int `json:"audio_tokens"`
}
