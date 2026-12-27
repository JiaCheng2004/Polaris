package openai

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/multipartstream"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/provider/mediaresponse"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// VoiceAdapter synthesizes and transcribes speech.
type VoiceAdapter struct {
	client        *Client
	model         string
	maxAudioBytes int64
}

func NewVoiceAdapter(client *Client, model string) *VoiceAdapter {
	return &VoiceAdapter{client: client, model: model, maxAudioBytes: mediaresponse.DefaultAudioBytes}
}

type speechRequest struct {
	Model          string   `json:"model"`
	Input          string   `json:"input"`
	Voice          string   `json:"voice"`
	ResponseFormat string   `json:"response_format,omitempty"`
	Speed          *float64 `json:"speed,omitempty"`
}

func (a *VoiceAdapter) TextToSpeech(ctx context.Context, req *modality.TTSRequest) (*modality.AudioResponse, error) {
	resp, err := a.client.Send(ctx, http.MethodPost, "/audio/speech", speechRequest{
		Model:          core.ProviderModelName(req.Model, a.model),
		Input:          req.Input,
		Voice:          req.Voice,
		ResponseFormat: req.ResponseFormat,
		Speed:          req.Speed,
	}, transport.WithLongBody(), transport.WithRetryable(), transport.WithAccept("*/*"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	audio, err := mediaresponse.Read(a.client.Client, resp, "audio response", a.maxAudioBytes,
		"audio/", "application/octet-stream", "binary/octet-stream")
	if err != nil {
		return nil, err
	}
	if err := transport.ValidateResponse(resp.Body, func() error {
		if len(audio) == 0 {
			return invalidResponse("returned an empty audio response.")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &modality.AudioResponse{
		Data:        audio,
		ContentType: core.FirstNonEmpty(resp.Header.Get("Content-Type"), audioContentType(req.ResponseFormat)),
	}, nil
}

// SpeechToText asks for JSON whatever the request wants: every model offers it, and
// no other format says what the transcript costs.
func (a *VoiceAdapter) SpeechToText(ctx context.Context, req *modality.STTRequest) (*modality.TranscriptResponse, error) {
	model := core.ProviderModelName(req.Model, a.model)
	whisper := strings.HasPrefix(model, "whisper")
	if !whisper && (req.ResponseFormat == "srt" || req.ResponseFormat == "vtt") {
		return nil, apierror.InvalidRequest("response_format_not_supported", "response_format",
			"This model does not report the times that captions need. Whisper models do.")
	}
	fields := []multipartstream.Field{{Name: "model", Value: model}}
	if whisper {
		fields = append(fields,
			multipartstream.Field{Name: "response_format", Value: "verbose_json"},
			multipartstream.Field{Name: "timestamp_granularities[]", Value: "segment"})
	} else {
		fields = append(fields, multipartstream.Field{Name: "response_format", Value: "json"})
	}
	if strings.HasPrefix(model, "gpt-transcribe") {
		fields = append(fields, multipartstream.Field{Name: "languages[]", Value: req.Language})
	} else {
		fields = append(fields, multipartstream.Field{Name: "language", Value: req.Language})
	}
	if req.Temperature != nil {
		fields = append(fields, multipartstream.Field{Name: "temperature", Value: strconv.FormatFloat(*req.Temperature, 'f', -1, 64)})
	}
	body, contentType, err := multipartstream.Buffer(fields, multipartstream.File{
		FieldName: "file", Filename: req.Filename, MediaType: req.ContentType, Body: bytes.NewReader(req.File),
	})
	if err != nil {
		return nil, err
	}

	var response transcriptResponse
	var transcript *modality.TranscriptResponse
	if err := a.client.DoJSON(ctx, transport.Request{
		Method:      http.MethodPost,
		Path:        "/audio/transcriptions",
		Body:        body,
		ContentType: contentType,
		Streaming:   true,
		Retryable:   true,
	}, &response, func() (err error) {
		transcript, err = response.canonical()
		return err
	}); err != nil {
		return nil, err
	}
	return transcript, nil
}

type transcriptResponse struct {
	Text      string     `json:"text"`
	Language  string     `json:"language"` // of Whisper models
	Languages []struct { // of gpt-transcribe
		Code string `json:"code"`
	} `json:"languages"`
	Duration float64                      `json:"duration"`
	Segments []modality.TranscriptSegment `json:"segments"`
	Usage    struct {
		Type         string  `json:"type"`
		Seconds      float64 `json:"seconds"`
		Input        int     `json:"input_tokens"`
		InputDetails struct {
			Text int `json:"text_tokens"`
		} `json:"input_token_details"`
		Output int `json:"output_tokens"`
		Total  int `json:"total_tokens"`
	} `json:"usage"`
	Error *openaicompat.WireError `json:"error"`
}

func (r *transcriptResponse) canonical() (*modality.TranscriptResponse, error) {
	if r.Error != nil {
		return nil, r.Error.Reported("OpenAI")
	}
	usage := r.Usage
	if min(r.Duration, usage.Seconds, float64(min(usage.Input, usage.InputDetails.Text, usage.Output, usage.Total))) < 0 {
		return nil, invalidResponse("returned negative usage counters.")
	}
	transcript := &modality.TranscriptResponse{Text: r.Text, Language: r.Language, Duration: r.Duration, Segments: r.Segments}
	if len(r.Languages) == 1 {
		transcript.Language = r.Languages[0].Code
	}
	switch usage.Type {
	case modality.TranscriptUsageDuration:
		transcript.Usage = &modality.TranscriptUsage{Type: usage.Type, Seconds: usage.Seconds}
	case modality.TranscriptUsageTokens:
		text := min(usage.InputDetails.Text, usage.Input)
		transcript.Usage = &modality.TranscriptUsage{Type: usage.Type, TranscriptTokens: &modality.TranscriptTokens{
			InputTokens:       usage.Input,
			InputTokenDetails: modality.TranscriptInputTokens{TextTokens: text, AudioTokens: usage.Input - text},
			OutputTokens:      usage.Output,
			TotalTokens:       max(usage.Total, usage.Input+usage.Output),
		}}
	}
	return transcript, nil
}

func audioContentType(format string) string {
	switch format {
	case "", "mp3":
		return "audio/mpeg"
	case "opus":
		return "audio/ogg"
	case "wav", "aac", "flac", "pcm":
		return "audio/" + format
	default:
		return "application/octet-stream"
	}
}
