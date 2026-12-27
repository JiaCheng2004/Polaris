package realtime

import (
	"context"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
	"github.com/gin-gonic/gin"
)

// transcription turns speech into text while it goes on.
var transcription = protocol[modality.StreamingTranscriptionSessionConfig, modality.StreamingTranscriptionClientEvent, modality.StreamingTranscriptionServerEvent]{
	kind:         durablesession.KindStreamingTranscription,
	object:       "audio.transcription.session",
	path:         "/v1/audio/transcriptions/stream/",
	idPrefix:     "sttsess_",
	secretPrefix: "sttsec_",

	complete:      completeTranscription,
	wanted:        wantedTranscription,
	choose:        chooseTranscription,
	connect:       connectTranscription,
	inspectInput:  inspectTranscriptionInput,
	inspectOutput: inspectTranscriptionOutput,
	opened: func(session modality.AudioSessionDescriptor) modality.StreamingTranscriptionServerEvent {
		return modality.StreamingTranscriptionServerEvent{
			Type: modality.StreamingTranscriptionServerEventSessionCreated, EventID: firstEventID,
			Session: (*modality.StreamingTranscriptionSessionDescriptor)(&session),
		}
	},
	failed: func(eventID string, failure *modality.AudioError) modality.StreamingTranscriptionServerEvent {
		return modality.StreamingTranscriptionServerEvent{Type: modality.StreamingTranscriptionServerEventError, EventID: eventID, Error: failure}
	},
}

func completeTranscription(_ *gwruntime.Snapshot, cfg *modality.StreamingTranscriptionSessionConfig) error {
	if strings.TrimSpace(cfg.Model) == "" {
		return apierror.InvalidRequest("missing_model", "model", "Field 'model' is required.")
	}
	yes := true
	if cfg.InterimResults == nil {
		cfg.InterimResults = &yes
	}
	if cfg.ReturnUtterances == nil {
		cfg.ReturnUtterances = &yes
	}
	return completeInputFormat(&cfg.InputAudioFormat, &cfg.SampleRateHz)
}

func wantedTranscription(cfg *modality.StreamingTranscriptionSessionConfig) endpoint.Selection {
	wanted := endpoint.Selection{
		Endpoint:     "streaming transcription",
		Model:        cfg.Model,
		Routing:      cfg.Routing,
		Modality:     modality.ModalityVoice,
		Capabilities: []modality.Capability{modality.CapabilityStreaming},
		Operation:    manifest.OperationTranscriptionLive,
	}
	if strings.TrimSpace(cfg.Language) != "" {
		wanted.Features = append(wanted.Features, "language_hint")
	}
	if *cfg.InterimResults {
		wanted.Features = append(wanted.Features, "interim_results")
	}
	if *cfg.ReturnUtterances {
		wanted.Features = append(wanted.Features, "utterance_segments")
	}
	return wanted
}

func chooseTranscription(c *gin.Context, deps endpoint.Deps, cfg *modality.StreamingTranscriptionSessionConfig) (provider.Model, error) {
	_, model, err := endpoint.Select(c, deps, wantedTranscription(cfg), (*provider.Registry).GetStreamingTranscriptionAdapter)
	cfg.Model, cfg.Routing = model.ID, nil
	return model, err
}

func connectTranscription(ctx context.Context, registry *provider.Registry, model provider.Model, cfg modality.StreamingTranscriptionSessionConfig) (conversation[modality.StreamingTranscriptionClientEvent, modality.StreamingTranscriptionServerEvent], error) {
	adapter, err := registry.GetStreamingTranscriptionAdapter(model.ID)
	if err != nil {
		return nil, err
	}
	return adapter.ConnectStreamingTranscription(ctx, &cfg)
}

var transcriptionMembers = map[string]member{
	modality.StreamingTranscriptionClientEventSessionUpdate:    {"session", true},
	modality.StreamingTranscriptionClientEventInputAudioAppend: {"audio", true},
	modality.StreamingTranscriptionClientEventInputAudioCommit: {},
	modality.StreamingTranscriptionClientEventSessionClose:     {},
}

func inspectTranscriptionInput(_ *gwruntime.Snapshot, event modality.StreamingTranscriptionClientEvent) (input, error) {
	seen := input{id: event.EventID, audio: event.Audio, close: event.Type == modality.StreamingTranscriptionClientEventSessionClose}
	if err := checkMembers(transcriptionMembers, event.Type, map[string]bool{"session": event.Session != nil, "audio": event.Audio != ""}); err != nil || event.Session == nil {
		return seen, err
	}
	return seen, checkUpdate(event.Session.Routing)
}

func inspectTranscriptionOutput(event *modality.StreamingTranscriptionServerEvent) output {
	return output{failure: event.Error}
}
