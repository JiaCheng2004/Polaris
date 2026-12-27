package realtime

import (
	"context"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
	"github.com/gin-gonic/gin"
)

// audio is a spoken conversation with a model.
var audio = protocol[modality.AudioSessionConfig, modality.AudioClientEvent, modality.AudioServerEvent]{
	kind:         durablesession.KindRealtimeAudio,
	object:       "audio.session",
	path:         "/v1/realtime/sessions/",
	idPrefix:     "audsess_",
	secretPrefix: "audsec_",
	responds:     true,
	cancel:       modality.AudioClientEvent{Type: modality.AudioClientEventResponseCancel},

	complete:      completeAudio,
	wanted:        wantedAudio,
	choose:        chooseAudio,
	connect:       connectAudio,
	inspectInput:  inspectAudioInput,
	inspectOutput: inspectAudioOutput,
	opened: func(session modality.AudioSessionDescriptor) modality.AudioServerEvent {
		return modality.AudioServerEvent{Type: modality.AudioServerEventSessionCreated, EventID: firstEventID, Session: &session}
	},
	failed: func(eventID string, failure *modality.AudioError) modality.AudioServerEvent {
		return modality.AudioServerEvent{Type: modality.AudioServerEventError, EventID: eventID, Error: failure}
	},
}

func completeAudio(snapshot *gwruntime.Snapshot, cfg *modality.AudioSessionConfig) error {
	if strings.TrimSpace(cfg.Model) == "" {
		return apierror.InvalidRequest("missing_model", "model", "Field 'model' is required.")
	}
	if len(cfg.Instructions) > maxInputTextBytes {
		return apierror.InvalidRequest("instructions_too_large", "instructions", "Field 'instructions' exceeds the realtime session text limit.")
	}
	if err := completeInputFormat(&cfg.InputAudioFormat, &cfg.SampleRateHz); err != nil {
		return err
	}
	if cfg.OutputAudioFormat == "" {
		cfg.OutputAudioFormat = modality.AudioFormatPCM16
	}
	if cfg.OutputAudioFormat != modality.AudioFormatPCM16 {
		return apierror.InvalidRequest("unsupported_output_audio_format", "output_audio_format", "Only pcm16 output audio is supported.")
	}
	if cfg.TurnDetection == nil {
		cfg.TurnDetection = &modality.TurnDetectionConfig{}
	}
	if strings.TrimSpace(cfg.TurnDetection.Mode) == "" {
		cfg.TurnDetection.Mode = modality.TurnDetectionManual
	}
	return requireManualTurns(snapshot, cfg.TurnDetection, "turn_detection.mode")
}

// completeInputFormat checks what a client sends, which is the same for all
// sessions.
func completeInputFormat(format *string, sampleRate *int) error {
	if *format == "" {
		*format = modality.AudioFormatPCM16
	}
	if *format != modality.AudioFormatPCM16 {
		return apierror.InvalidRequest("unsupported_input_audio_format", "input_audio_format", "Only pcm16 input audio is supported.")
	}
	if *sampleRate == 0 {
		*sampleRate = sampleRateHz
	}
	if *sampleRate != sampleRateHz {
		return apierror.InvalidRequest("unsupported_sample_rate", "sample_rate_hz", "Only 16000 Hz audio sessions are supported.")
	}
	return nil
}

// requireManualTurns keeps the budgets of projects hard: a model that decides by
// itself when to answer does not wait until the answer before is paid.
func requireManualTurns(snapshot *gwruntime.Snapshot, detection *modality.TurnDetectionConfig, param string) error {
	if detection == nil || strings.TrimSpace(detection.Mode) != modality.TurnDetectionServerVAD || snapshot.Config.Auth.Mode != config.AuthModeProject {
		return nil
	}
	return apierror.InvalidRequest("unbounded_turn_detection", param, "Realtime sessions of projects require manual turn creation, so that a budget can limit every response.")
}

func wantedAudio(cfg *modality.AudioSessionConfig) endpoint.Selection {
	wanted := endpoint.Selection{
		Endpoint:     "audio sessions",
		Model:        cfg.Model,
		Routing:      cfg.Routing,
		Modality:     modality.ModalityAudio,
		Capabilities: []modality.Capability{modality.CapabilityAudioInput, modality.CapabilityAudioOutput},
		Operation:    manifest.OperationRealtimeSession,
	}
	if cfg.TurnDetection.Mode != modality.TurnDetectionManual {
		wanted.Features = []string{"server_turn_detection"}
	}
	return wanted
}

func chooseAudio(c *gin.Context, deps endpoint.Deps, cfg *modality.AudioSessionConfig) (provider.Model, error) {
	adapter, model, err := endpoint.Select(c, deps, wantedAudio(cfg), (*provider.Registry).GetAudioAdapter)
	if err != nil {
		return provider.Model{}, err
	}
	cfg.Model, cfg.Routing = model.ID, nil
	cfg.Voice = strings.TrimSpace(cfg.Voice)
	if len(model.Voices) > 0 {
		if cfg.Voice == "" {
			cfg.Voice = model.Voices[0]
		}
		if !endpoint.Offers(model.Voices, cfg.Voice) {
			return provider.Model{}, apierror.InvalidRequest("unknown_voice", "voice", "Requested voice is not supported by this model.")
		}
	}
	return model, adapter.ValidateConfig(cfg)
}

func connectAudio(ctx context.Context, registry *provider.Registry, model provider.Model, cfg modality.AudioSessionConfig) (conversation[modality.AudioClientEvent, modality.AudioServerEvent], error) {
	adapter, err := registry.GetAudioAdapter(model.ID)
	if err != nil {
		return nil, err
	}
	cfg.MaxOutputTokens = model.MaxOutputTokens
	return adapter.Connect(ctx, &cfg)
}

var audioMembers = map[string]member{
	modality.AudioClientEventSessionUpdate:    {"session", true},
	modality.AudioClientEventInputAudioAppend: {"audio", true},
	modality.AudioClientEventInputAudioCommit: {},
	modality.AudioClientEventInputText:        {"text", true},
	modality.AudioClientEventResponseCreate:   {"response", false},
	modality.AudioClientEventResponseCancel:   {"response_id", false},
	modality.AudioClientEventSessionClose:     {},
}

func inspectAudioInput(snapshot *gwruntime.Snapshot, event modality.AudioClientEvent) (input, error) {
	seen := input{
		id:       event.EventID,
		audio:    event.Audio,
		text:     len(event.Text),
		response: event.Type == modality.AudioClientEventResponseCreate,
		cancel:   event.Type == modality.AudioClientEventResponseCancel,
		close:    event.Type == modality.AudioClientEventSessionClose,
	}
	if event.Response != nil {
		seen.text += len(event.Response.Instructions)
	}
	if event.Session != nil {
		seen.text += len(event.Session.Instructions)
	}
	if err := checkMembers(audioMembers, event.Type, map[string]bool{
		"session":     event.Session != nil,
		"audio":       event.Audio != "",
		"text":        event.Text != "",
		"response":    event.Response != nil,
		"response_id": event.ResponseID != "",
	}); err != nil || event.Session == nil {
		return seen, err
	}
	if err := checkUpdate(event.Session.Routing); err != nil {
		return seen, err
	}
	return seen, requireManualTurns(snapshot, event.Session.TurnDetection, "session.turn_detection.mode")
}

func inspectAudioOutput(event *modality.AudioServerEvent) output {
	if event.Usage != nil {
		usage := event.Usage.Normalized()
		event.Usage = &usage
	}
	return output{
		partOfResponse: strings.HasPrefix(event.Type, "response."),
		responseID:     event.ResponseID,
		last:           event.Type == modality.AudioServerEventResponseCompleted || event.Type == modality.AudioServerEventError,
		refused:        event.ResponseRefused,
		audio:          event.Audio,
		text:           len(event.Text) + len(event.Transcript),
		usage:          event.Usage,
		failure:        event.Error,
	}
}

// firstEventID is the ID of session.created. Adapters number their events from 1.
const firstEventID = "evt_000000"
