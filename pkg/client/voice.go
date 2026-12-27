package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
)

// SpeechRequest is the text to read aloud.
type SpeechRequest struct {
	Model          string          `json:"model"`
	Routing        *RoutingOptions `json:"routing,omitempty"`
	Input          string          `json:"input"`
	Voice          string          `json:"voice"`
	ResponseFormat string          `json:"response_format,omitempty"` // mp3, opus, aac, flac, wav, pcm
	Speed          *float64        `json:"speed,omitempty"`
}

// Audio is a recording in memory.
type Audio struct {
	Data        []byte
	ContentType string
}

// TranscriptionRequest is a recording to write down. A Filename with the right
// extension helps the provider to read it.
type TranscriptionRequest struct {
	Model          string
	Routing        *RoutingOptions
	File           []byte
	Filename       string
	ContentType    string
	Language       string
	ResponseFormat string // json, text, srt, vtt
	Temperature    *float64
}

// TranscriptionResponse is what is said in a recording. Text is always set. Models
// differ in how much they tell besides it, and formats other than json have
// nothing else.
type TranscriptionResponse struct {
	Text     string              `json:"text,omitempty"`
	Language string              `json:"language,omitempty"`
	Duration float64             `json:"duration,omitempty"` // in seconds
	Segments []TranscriptSegment `json:"segments,omitempty"`
	Usage    *TranscriptUsage    `json:"usage,omitempty"`
	// Raw is the answer as the gateway sent it.
	Raw         []byte `json:"-"`
	ContentType string `json:"-"`
	Format      string `json:"-"` // the requested format
}

// TranscriptSegment is a passage of a transcript with its times in seconds.
type TranscriptSegment struct {
	ID    int     `json:"id"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

// TranscriptUsage is what the provider charges for. Type is "duration", with
// Seconds, or "tokens", with the token counts.
type TranscriptUsage struct {
	Type              string  `json:"type"`
	Seconds           float64 `json:"seconds,omitempty"`
	InputTokens       int     `json:"input_tokens,omitempty"`
	InputTokenDetails struct {
		TextTokens  int `json:"text_tokens"`
		AudioTokens int `json:"audio_tokens"`
	} `json:"input_token_details,omitzero"`
	OutputTokens int `json:"output_tokens,omitempty"`
	TotalTokens  int `json:"total_tokens,omitempty"`
}

// CreateSpeech creates a speech.
func (c *Client) CreateSpeech(ctx context.Context, req *SpeechRequest) (*Audio, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal JSON body: %w", err)
	}
	resp, err := c.do(ctx, call{
		method: http.MethodPost, url: c.endpoint("/v1/audio/speech", nil), accept: "*/*",
		contentType: "application/json", body: bytes.NewReader(payload),
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := readBody(resp, c.maxResponseBytes)
	if err != nil {
		return nil, responseError(resp, fmt.Errorf("read speech response: %w", err))
	}
	return &Audio{Data: data, ContentType: resp.Header.Get("Content-Type")}, nil
}

// CreateTranscription creates a transcription.
func (c *Client) CreateTranscription(ctx context.Context, req *TranscriptionRequest) (*TranscriptionResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	form := newMultipartForm()
	form.field("model", req.Model)
	form.jsonField("routing", req.Routing)
	form.field("language", req.Language)
	form.field("response_format", req.ResponseFormat)
	if req.Temperature != nil {
		form.field("temperature", strconv.FormatFloat(*req.Temperature, 'f', -1, 64))
	}
	form.file("file", req.Filename, req.ContentType, req.File)

	resp, err := c.postForm(ctx, "/v1/audio/transcriptions", "*/*", form)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	response, err := c.decodeTranscription(resp, firstNonEmpty(req.ResponseFormat, "json"))
	if err != nil {
		return nil, responseError(resp, fmt.Errorf("read transcription response: %w", err))
	}
	return response, nil
}

func (c *Client) decodeTranscription(resp *http.Response, format string) (*TranscriptionResponse, error) {
	response := &TranscriptionResponse{ContentType: resp.Header.Get("Content-Type"), Format: format}
	if format != "json" {
		payload, err := readBody(resp, c.maxResponseBytes)
		response.Raw, response.Text = payload, string(payload)
		return response, err
	}
	payload, err := c.readJSON(resp)
	if err != nil {
		return nil, err
	}
	response.Raw = payload
	return response, json.Unmarshal(payload, response)
}
