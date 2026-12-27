// Package audiohelper holds what the realtime audio sessions of several
// providers share, and a session that is built from three separate models.
package audiohelper

import (
	"context"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

type (
	// Transcriber turns speech into text.
	Transcriber func(ctx context.Context, req *modality.STTRequest) (*modality.TranscriptResponse, error)
	// Synthesizer turns text into speech.
	Synthesizer func(ctx context.Context, req *modality.TTSRequest) (*modality.AudioResponse, error)
)

// CascadeOptions names the models of a cascade and the calls that reach them.
type CascadeOptions struct {
	// Model is the name of the audio model that the cascade serves.
	Model      string
	Pipeline   config.AudioPipelineConfig
	Chat       modality.ChatAdapter
	Transcribe Transcriber
	Synthesize Synthesizer
	// SynthesisRateHz is the sample rate of what Synthesize returns as "pcm".
	// The responses do not state it, and assuming the wrong one distorts both the
	// sound and the billed duration.
	SynthesisRateHz int
}

// CascadeAdapter answers speech by running a transcription, a chat, and a speech
// synthesis model one after another. It cannot detect when a speaker stops, so
// clients end their turns themselves.
type CascadeAdapter struct {
	options CascadeOptions
}

// NewCascadeAdapter returns an adapter that serves options.
func NewCascadeAdapter(options CascadeOptions) *CascadeAdapter {
	return &CascadeAdapter{options: options}
}

// PipelineModels returns the models of pipeline with the provider's name in
// front of those that lack one. It reports false if a model is missing.
func PipelineModels(provider string, pipeline config.AudioPipelineConfig) (config.AudioPipelineConfig, bool) {
	complete := true
	for _, model := range []*string{&pipeline.ChatModel, &pipeline.STTModel, &pipeline.TTSModel} {
		*model = strings.TrimSpace(*model)
		if *model == "" {
			complete = false
		} else if !strings.Contains(*model, "/") {
			*model = provider + "/" + *model
		}
	}
	return pipeline, complete
}

// ValidateConfig checks the cascade and a session configuration without calling
// a provider.
func (a *CascadeAdapter) ValidateConfig(cfg *modality.AudioSessionConfig) error {
	_, err := a.settings(cfg)
	return err
}

// Connect starts a session. Providers are called when the client commits input.
func (a *CascadeAdapter) Connect(ctx context.Context, cfg *modality.AudioSessionConfig) (modality.AudioSession, error) {
	settings, err := a.settings(cfg)
	if err != nil {
		return nil, err
	}
	return newCascadeSession(ctx, a.options, settings), nil
}

func (a *CascadeAdapter) settings(cfg *modality.AudioSessionConfig) (modality.AudioSessionConfig, error) {
	if a == nil || a.options.Chat == nil || a.options.Transcribe == nil || a.options.Synthesize == nil || a.options.SynthesisRateHz <= 0 {
		return modality.AudioSessionConfig{}, apierror.NewError(http.StatusServiceUnavailable, "provider_error", "adapter_unavailable", "", "Audio adapter is unavailable.")
	}
	return NewSettings(a.options.Model, cfg, modality.TurnDetectionManual)
}
