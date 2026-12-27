package media

import (
	"cmp"
	"context"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/gateway/responsecache"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
	"github.com/gin-gonic/gin"
)

// speechTypes are the formats of speech with their content types.
var speechTypes = map[string]string{
	"mp3": "audio/mpeg", "opus": "audio/ogg", "aac": "audio/aac", "flac": "audio/flac", "wav": "audio/wav", "pcm": "audio/pcm",
}

// Speak handles POST /v1/audio/speech.
func (h *Handler) Speak(c *gin.Context) error {
	var req modality.TTSRequest
	if err := endpoint.DecodeJSON(c, &req); err != nil {
		return err
	}
	if err := validateSpeech(&req); err != nil {
		return err
	}
	var features []string
	if req.Speed != nil {
		features = append(features, "speed_control")
	}
	adapter, model, err := endpoint.Select(c, h.deps, endpoint.Selection{
		Endpoint:     "audio speech",
		Model:        req.Model,
		Routing:      req.Routing,
		Modality:     modality.ModalityVoice,
		Capabilities: []modality.Capability{modality.CapabilityTTS},
		Operation:    manifest.OperationSpeechCreate,
		Features:     features,
	}, (*provider.Registry).GetVoiceAdapter)
	if err != nil {
		return err
	}
	if !endpoint.Offers(model.Voices, req.Voice) {
		return apierror.InvalidRequest("unknown_voice", "voice", "Requested voice is not supported by this model.")
	}
	req.Model, req.Routing = model.ID, nil

	estimate := endpoint.Estimate(model)
	estimate.Characters = utf8.RuneCountInString(req.Input)
	responsecache.Bypass(c)
	response, err := endpoint.Call(c, h.deps, model, endpoint.UpTo(estimate),
		func(ctx context.Context) (*modality.AudioResponse, error) { return adapter.TextToSpeech(ctx, &req) },
		func(_ *modality.AudioResponse, outcome *middleware.RequestOutcome) {
			outcome.Characters, outcome.UsageComplete = estimate.Characters, true
		})
	if err != nil {
		return err
	}
	contentType := response.ContentType // may say more than the format, such as a sample rate
	if !strings.HasPrefix(contentType, "audio/") {
		contentType = speechTypes[req.ResponseFormat]
	}
	c.Data(http.StatusOK, contentType, response.Data)
	return nil
}

func validateSpeech(req *modality.TTSRequest) error {
	if strings.TrimSpace(req.Model) == "" {
		return apierror.InvalidRequest("missing_model", "model", "Field 'model' is required.")
	}
	if strings.TrimSpace(req.Input) == "" {
		return apierror.InvalidRequest("missing_input", "input", "Field 'input' is required.")
	}
	if strings.TrimSpace(req.Voice) == "" {
		return apierror.InvalidRequest("missing_voice", "voice", "Field 'voice' is required.")
	}
	req.ResponseFormat = cmp.Or(req.ResponseFormat, "mp3")
	if _, known := speechTypes[req.ResponseFormat]; !known {
		return apierror.InvalidRequest("invalid_response_format", "response_format", "Field 'response_format' must be one of mp3, opus, aac, flac, wav, or pcm.")
	}
	if req.Speed != nil && (*req.Speed < 0.25 || *req.Speed > 4.0) {
		return apierror.InvalidRequest("invalid_speed", "speed", "Field 'speed' must be between 0.25 and 4.0.")
	}
	return nil
}
