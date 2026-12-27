package audiohelper

import (
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// NewSettings returns the settings of a session created with cfg, which may be
// nil. The session reports as model unless cfg names it differently. turnModes
// lists the turn detection modes it supports.
func NewSettings(model string, cfg *modality.AudioSessionConfig, turnModes ...string) (modality.AudioSessionConfig, error) {
	settings := modality.AudioSessionConfig{
		Model:             model,
		InputAudioFormat:  modality.AudioFormatPCM16,
		OutputAudioFormat: modality.AudioFormatPCM16,
		SampleRateHz:      ClientSampleRateHz,
		TurnDetection:     &modality.TurnDetectionConfig{Mode: modality.TurnDetectionManual},
	}
	if cfg == nil {
		return settings, nil
	}
	if name := strings.TrimSpace(cfg.Model); name != "" {
		settings.Model = name
	}
	settings.MaxOutputTokens = cfg.MaxOutputTokens
	return UpdateSettings(settings, *cfg, turnModes...)
}

// UpdateSettings returns settings with the fields that update sets. An update
// that asks for anything the session cannot do changes nothing.
func UpdateSettings(settings, update modality.AudioSessionConfig, turnModes ...string) (modality.AudioSessionConfig, error) {
	if model := strings.TrimSpace(update.Model); model != "" && model != settings.Model {
		return settings, apierror.InvalidRequest("model_immutable", "model", "Audio session model cannot be changed after creation.")
	}
	if format := strings.TrimSpace(update.InputAudioFormat); format != "" && format != modality.AudioFormatPCM16 {
		return settings, apierror.InvalidRequest("unsupported_input_audio_format", "input_audio_format", "Only pcm16 input audio is supported.")
	}
	if format := strings.TrimSpace(update.OutputAudioFormat); format != "" && format != modality.AudioFormatPCM16 {
		return settings, apierror.InvalidRequest("unsupported_output_audio_format", "output_audio_format", "Only pcm16 output audio is supported.")
	}
	if update.SampleRateHz != 0 && update.SampleRateHz != ClientSampleRateHz {
		return settings, apierror.InvalidRequest("unsupported_sample_rate", "sample_rate_hz", "Only 16000 Hz audio sessions are supported.")
	}
	if update.TurnDetection != nil {
		detection := *update.TurnDetection
		detection.Mode = strings.TrimSpace(detection.Mode)
		if detection.Mode == "" {
			detection.Mode = modality.TurnDetectionManual
		}
		if !slices.Contains(turnModes, detection.Mode) {
			return settings, apierror.InvalidRequest("unsupported_turn_detection", "turn_detection.mode", "Requested turn detection mode is not supported by this model.")
		}
		if detection.SilenceMS < 0 || detection.PrefixPaddingMS < 0 {
			return settings, apierror.InvalidRequest("invalid_turn_detection", "turn_detection", "Turn detection durations must not be negative.")
		}
		settings.TurnDetection = &detection
	}
	if voice := strings.TrimSpace(update.Voice); voice != "" {
		settings.Voice = voice
	}
	if instructions := strings.TrimSpace(update.Instructions); instructions != "" {
		settings.Instructions = instructions
	}
	return settings, nil
}
