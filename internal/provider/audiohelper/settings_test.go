package audiohelper

import (
	"errors"
	"reflect"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func errorCode(err error) string {
	var reported *apierror.APIError
	if !errors.As(err, &reported) {
		return ""
	}
	return reported.Code
}

func TestNewSettingsFillsInDefaults(t *testing.T) {
	want := modality.AudioSessionConfig{
		Model: "openai/voice", InputAudioFormat: "pcm16", OutputAudioFormat: "pcm16", SampleRateHz: 16000,
		TurnDetection: &modality.TurnDetectionConfig{Mode: "manual"},
	}
	for _, cfg := range []*modality.AudioSessionConfig{nil, {}, {Model: " ", TurnDetection: &modality.TurnDetectionConfig{}}} {
		got, err := NewSettings("openai/voice", cfg, modality.TurnDetectionManual)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("NewSettings(%+v) = %+v, %v", cfg, got, err)
		}
	}
	got, err := NewSettings("openai/voice", &modality.AudioSessionConfig{Model: "alias", Voice: " nova ", Instructions: " Be brief. ", MaxOutputTokens: 7}, modality.TurnDetectionManual)
	if err != nil || got.Model != "alias" || got.Voice != "nova" || got.Instructions != "Be brief." || got.MaxOutputTokens != 7 {
		t.Fatalf("settings = %+v, %v", got, err)
	}
}

func TestUpdateSettingsRefusesWhatTheSessionCannotDo(t *testing.T) {
	settings, err := NewSettings("openai/voice", nil, modality.TurnDetectionManual)
	if err != nil {
		t.Fatal(err)
	}
	for want, update := range map[string]modality.AudioSessionConfig{
		"model_immutable":                 {Model: "openai/other"},
		"unsupported_input_audio_format":  {InputAudioFormat: "opus"},
		"unsupported_output_audio_format": {OutputAudioFormat: "mp3"},
		"unsupported_sample_rate":         {SampleRateHz: 24000},
		"unsupported_turn_detection":      {TurnDetection: &modality.TurnDetectionConfig{Mode: "server_vad"}},
		"invalid_turn_detection":          {TurnDetection: &modality.TurnDetectionConfig{SilenceMS: -1}},
	} {
		update.Voice = "nova"
		updated, err := UpdateSettings(settings, update, modality.TurnDetectionManual)
		if errorCode(err) != want {
			t.Fatalf("error = %v, want code %s", err, want)
		}
		if !reflect.DeepEqual(updated, settings) {
			t.Fatalf("%s: a refused update changed the settings to %+v", want, updated)
		}
	}
}

func TestUpdateSettingsChangesOnlyWhatIsSet(t *testing.T) {
	settings, err := NewSettings("openai/voice", &modality.AudioSessionConfig{Voice: "nova", Instructions: "Be brief."}, modality.TurnDetectionManual)
	if err != nil {
		t.Fatal(err)
	}
	detection := &modality.TurnDetectionConfig{Mode: "server_vad", SilenceMS: 300}
	updated, err := UpdateSettings(settings, modality.AudioSessionConfig{Model: "openai/voice", TurnDetection: detection}, modality.TurnDetectionManual, modality.TurnDetectionServerVAD)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Voice != "nova" || updated.Instructions != "Be brief." || *updated.TurnDetection != *detection {
		t.Fatalf("settings = %+v", updated)
	}
	detection.Mode = "changed by the caller"
	if updated.TurnDetection.Mode != "server_vad" || settings.TurnDetection.Mode != "manual" {
		t.Fatal("settings share memory with an update")
	}
}
