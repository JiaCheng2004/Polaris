package media

import (
	"bytes"
	"cmp"
	"context"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/gateway/responsecache"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
	"github.com/gin-gonic/gin"
)

// Transcribe handles POST /v1/audio/transcriptions.
func (h *Handler) Transcribe(c *gin.Context) error {
	req, err := readTranscription(c)
	if err != nil {
		return err
	}
	captions := req.ResponseFormat == "srt" || req.ResponseFormat == "vtt"
	var features []string
	if req.Language != "" {
		features = append(features, "language_hint")
	}
	if captions {
		features = append(features, "timed_segments")
	}
	if req.Temperature != nil {
		features = append(features, "sampling_temperature")
	}
	adapter, model, err := endpoint.Select(c, h.deps, endpoint.Selection{
		Endpoint:     "audio transcription",
		Model:        req.Model,
		Routing:      req.Routing,
		Modality:     modality.ModalityVoice,
		Capabilities: []modality.Capability{modality.CapabilitySTT},
		Operation:    manifest.OperationTranscription,
		Features:     features,
	}, (*provider.Registry).GetVoiceAdapter)
	if err != nil {
		return err
	}
	if !endpoint.Offers(model.Formats, strings.TrimPrefix(filepath.Ext(req.Filename), ".")) {
		return apierror.InvalidRequest("unsupported_audio_format", "file", "Uploaded audio format is not supported by this model.")
	}
	req.Model, req.Routing = model.ID, nil

	responsecache.Bypass(c)
	// The size of a compressed recording does not limit how long it plays, which is
	// what providers charge for. The operator's ceiling applies instead.
	budget := endpoint.Budget{Estimates: []pricing.EstimateRequest{endpoint.Estimate(model)}}
	response, err := endpoint.Call(c, h.deps, model, budget,
		func(ctx context.Context) (*modality.TranscriptResponse, error) {
			response, err := adapter.SpeechToText(ctx, req)
			if err == nil && captions && response.Text != "" && len(response.Segments) == 0 {
				return nil, apierror.InvalidResponse(model.Provider + " returned a transcript without the times that captions need.")
			}
			return response, err
		},
		measureTranscript)
	if err != nil {
		return err
	}
	switch req.ResponseFormat {
	case "text":
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(response.Text))
	case "srt":
		c.Data(http.StatusOK, "application/x-subrip; charset=utf-8", subRip(response.Segments))
	case "vtt":
		c.Data(http.StatusOK, "text/vtt; charset=utf-8", webVTT(response.Segments))
	default:
		c.JSON(http.StatusOK, response)
	}
	return nil
}

func measureTranscript(response *modality.TranscriptResponse, outcome *middleware.RequestOutcome) {
	outcome.AudioSeconds = response.Duration
	if usage := response.Usage; usage != nil {
		outcome.AudioSeconds = cmp.Or(usage.Seconds, response.Duration)
		if tokens := usage.TranscriptTokens; tokens != nil {
			outcome.PromptTokens, outcome.InputAudioTokens = tokens.InputTokenDetails.TextTokens, tokens.InputTokenDetails.AudioTokens
			outcome.CompletionTokens, outcome.TotalTokens = tokens.OutputTokens, tokens.TotalTokens
			outcome.TokenSource = modality.TokenCountSourceProviderReported
		}
	}
	outcome.UsageComplete = outcome.AudioSeconds > 0 || outcome.TotalTokens > 0
}

func readTranscription(c *gin.Context) (*modality.STTRequest, error) {
	var file endpoint.File
	form, err := endpoint.ReadForm(c,
		[]string{"model", "language", "response_format", "temperature", "routing"},
		map[string]func(*multipart.Part) error{"file": file.Read},
	)
	if err != nil {
		return nil, err
	}
	req := &modality.STTRequest{
		Model:          form["model"],
		File:           file.Data,
		Filename:       file.Name,
		ContentType:    file.ContentType,
		Language:       strings.TrimSpace(form["language"]),
		ResponseFormat: cmp.Or(form["response_format"], "json"),
	}
	if req.Routing, err = endpoint.ParseRouting(form["routing"]); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Model) == "" {
		return nil, apierror.InvalidRequest("missing_model", "model", "Field 'model' is required.")
	}
	if len(req.File) == 0 {
		return nil, apierror.InvalidRequest("missing_file", "file", "Form field 'file' is required.")
	}
	switch req.ResponseFormat {
	case "json", "text", "srt", "vtt":
	default:
		return nil, apierror.InvalidRequest("invalid_response_format", "response_format", "Field 'response_format' must be one of json, text, srt, or vtt.")
	}
	if text := strings.TrimSpace(form["temperature"]); text != "" {
		temperature, err := strconv.ParseFloat(text, 64)
		if err != nil || !(temperature >= 0 && temperature <= 1) { // not a number compares as false
			return nil, apierror.InvalidRequest("invalid_temperature", "temperature", "Field 'temperature' must be a number between 0 and 1.")
		}
		req.Temperature = &temperature
	}
	if filepath.Ext(req.Filename) == "" {
		// Providers go by the extension, and what a browser has recorded has no name.
		if format := audioFormat(req.File); format != "" {
			req.Filename = "recording." + format
		}
	}
	return req, nil
}

// audioFormat recognizes a recording by its first bytes.
func audioFormat(data []byte) string {
	at := func(offset int, signature string) bool {
		return len(data) >= offset && bytes.HasPrefix(data[offset:], []byte(signature))
	}
	switch {
	case at(0, "RIFF") && at(8, "WAVE"):
		return "wav"
	case at(0, "fLaC"):
		return "flac"
	case at(0, "OggS"):
		return "ogg"
	case at(0, "\x1a\x45\xdf\xa3"):
		return "webm"
	case at(4, "ftypM4A"):
		return "m4a"
	case at(4, "ftyp"):
		return "mp4"
	case at(0, "ID3"), len(data) > 1 && data[0] == 0xff && data[1]&0xe6 == 0xe2: // a frame of MPEG audio, layer 3
		return "mp3"
	default:
		return ""
	}
}
