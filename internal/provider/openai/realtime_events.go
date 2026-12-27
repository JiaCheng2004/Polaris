package openai

import (
	"encoding/base64"
	"encoding/json"
	"math"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/audiohelper"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/openaicompat"
)

// realtimeEventTypes maps the server events that concern clients to the events of
// a session. The names without output_ are those of the API's beta.
var realtimeEventTypes = map[string]string{
	"session.updated":                        modality.AudioServerEventSessionUpdated,
	"input_audio_buffer.committed":           modality.AudioServerEventInputAudioCommitted,
	"response.created":                       modality.AudioServerEventResponseCreated,
	"response.output_audio.delta":            modality.AudioServerEventResponseAudioDelta,
	"response.audio.delta":                   modality.AudioServerEventResponseAudioDelta,
	"response.output_audio.done":             modality.AudioServerEventResponseAudioDone,
	"response.audio.done":                    modality.AudioServerEventResponseAudioDone,
	"response.output_audio_transcript.delta": modality.AudioServerEventResponseTranscriptDelta,
	"response.audio_transcript.delta":        modality.AudioServerEventResponseTranscriptDelta,
	"response.output_audio_transcript.done":  modality.AudioServerEventResponseTranscriptDone,
	"response.audio_transcript.done":         modality.AudioServerEventResponseTranscriptDone,
	"response.output_text.delta":             modality.AudioServerEventResponseTextDelta,
	"response.text.delta":                    modality.AudioServerEventResponseTextDelta,
	"response.output_text.done":              modality.AudioServerEventResponseTextDone,
	"response.text.done":                     modality.AudioServerEventResponseTextDone,
	"response.done":                          modality.AudioServerEventResponseCompleted,
	"error":                                  modality.AudioServerEventError,
}

// realtimeEvent is a server event in the terms of a session.
type realtimeEvent struct {
	modality.AudioServerEvent
	voice   string // of a response that was created
	pcm     []byte // of an audio delta, at pcmSampleRateHz
	done    bool   // the response has ended, whatever the reason
	failure error  // what OpenAI reported as failed
	command string // the command that an error answers, if known
}

// parseRealtimeEvent translates one message. It returns nil for events that do
// not concern clients.
func parseRealtimeEvent(message []byte) (*realtimeEvent, error) {
	var header struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(message, &header); err != nil || header.Type == "" {
		return nil, errMalformedRealtimeEvent()
	}
	eventType, relevant := realtimeEventTypes[header.Type]
	if !relevant {
		return nil, nil
	}
	if eventType == modality.AudioServerEventError {
		return parseRealtimeError(message)
	}

	var wire struct {
		ResponseID string            `json:"response_id"`
		Delta      string            `json:"delta"`
		Text       string            `json:"text"`
		Transcript string            `json:"transcript"`
		Response   *realtimeResponse `json:"response"`
	}
	if err := json.Unmarshal(message, &wire); err != nil {
		return nil, errMalformedRealtimeEvent()
	}
	event := &realtimeEvent{Type: eventType, ResponseID: wire.ResponseID}
	switch eventType {
	case modality.AudioServerEventSessionUpdated, modality.AudioServerEventInputAudioCommitted:
		return event, nil
	case modality.AudioServerEventResponseCreated:
		if wire.Response != nil {
			event.ResponseID, event.voice = wire.Response.ID, wire.Response.Audio.Output.Voice
		}
	case modality.AudioServerEventResponseCompleted:
		if wire.Response == nil || wire.Response.Usage.impossible() {
			return nil, errMalformedRealtimeEvent()
		}
		event = wire.Response.ended()
	case modality.AudioServerEventResponseAudioDelta:
		pcm, err := base64.StdEncoding.DecodeString(wire.Delta)
		if err != nil {
			return nil, errMalformedRealtimeEvent()
		}
		event.pcm = pcm
	case modality.AudioServerEventResponseTranscriptDelta:
		event.Transcript = wire.Delta
	case modality.AudioServerEventResponseTranscriptDone:
		event.Transcript = wire.Transcript
	case modality.AudioServerEventResponseTextDelta:
		event.Text = wire.Delta
	case modality.AudioServerEventResponseTextDone:
		event.Text = wire.Text
	}
	if event.ResponseID == "" {
		return nil, errMalformedRealtimeEvent()
	}
	return event, nil
}

func parseRealtimeError(message []byte) (*realtimeEvent, error) {
	var wire struct {
		Error *openaicompat.WireError `json:"error"`
	}
	var origin struct {
		Error struct {
			EventID string `json:"event_id"`
		} `json:"error"`
	}
	if err := json.Unmarshal(message, &wire); err != nil || wire.Error == nil {
		return nil, errMalformedRealtimeEvent()
	}
	_ = json.Unmarshal(message, &origin)
	event := &realtimeEvent{failure: wire.Error.Reported(realtimeProvider), command: commandOf(origin.Error.EventID)}
	if wire.Error.Code == "response_cancel_not_active" {
		event.command = commandCancelResponse
	}
	event.AudioServerEvent = audiohelper.ErrorEvent(event.failure)
	return event, nil
}

// realtimeResponse is the state of a response at its beginning and end.
type realtimeResponse struct {
	ID    string `json:"id"`
	Audio struct {
		Output struct {
			Voice string `json:"voice"`
		} `json:"output"`
	} `json:"audio"`
	Status        string `json:"status"`
	StatusDetails struct {
		Reason string                  `json:"reason"`
		Error  *openaicompat.WireError `json:"error"`
	} `json:"status_details"`
	Usage *realtimeUsage `json:"usage"`
}

// ended returns the last event of a response. OpenAI announces every end with the
// same event; only the status tells a completed response from the others.
func (r *realtimeResponse) ended() *realtimeEvent {
	event := &realtimeEvent{done: true}
	switch r.Status {
	case "completed":
		event.AudioServerEvent = modality.AudioServerEvent{Type: modality.AudioServerEventResponseCompleted, ResponseID: r.ID}
	case "cancelled":
		event.AudioServerEvent = audiohelper.ResponseCancelled(r.ID, r.StatusDetails.Reason)
	case "incomplete":
		event.AudioServerEvent = audiohelper.ResponseIncomplete(r.ID, r.StatusDetails.Reason)
	case "failed":
		cause := r.StatusDetails.Error
		if cause == nil {
			cause = &openaicompat.WireError{}
		}
		event.failure = cause.Reported(realtimeProvider)
		event.AudioServerEvent = audiohelper.ResponseFailed(r.ID, event.failure)
	default:
		event.failure = invalidResponse("ended a response without saying how.")
		event.AudioServerEvent = audiohelper.ResponseFailed(r.ID, event.failure)
	}
	event.Usage = r.Usage.reported()
	return event
}

type realtimeUsage struct {
	InputTokens       int `json:"input_tokens"`
	OutputTokens      int `json:"output_tokens"`
	TotalTokens       int `json:"total_tokens"`
	InputTokenDetails struct {
		AudioTokens         int `json:"audio_tokens"`
		CachedTokens        int `json:"cached_tokens"`
		CachedTokensDetails struct {
			AudioTokens int `json:"audio_tokens"`
		} `json:"cached_tokens_details"`
	} `json:"input_token_details"`
	OutputTokenDetails struct {
		AudioTokens int `json:"audio_tokens"`
	} `json:"output_token_details"`
}

// impossible reports counts that would turn into a negative price.
func (u *realtimeUsage) impossible() bool {
	return u != nil && (u.InputTokens > math.MaxInt-u.OutputTokens || min(u.InputTokens, u.OutputTokens, u.TotalTokens, u.InputTokenDetails.AudioTokens,
		u.InputTokenDetails.CachedTokens, u.InputTokenDetails.CachedTokensDetails.AudioTokens, u.OutputTokenDetails.AudioTokens) < 0)
}

// reported splits the totals by the kinds that are priced differently. It returns
// nil if OpenAI reported nothing.
func (u *realtimeUsage) reported() *modality.AudioUsage {
	if u == nil || *u == (realtimeUsage{}) {
		return nil
	}
	inputAudio, outputAudio := u.InputTokenDetails.AudioTokens, u.OutputTokenDetails.AudioTokens
	cachedAudio := min(u.InputTokenDetails.CachedTokensDetails.AudioTokens, inputAudio)
	usage := &modality.AudioUsage{
		InputAudioTokens:  inputAudio,
		OutputAudioTokens: outputAudio,
		CachedAudioTokens: cachedAudio,
		CachedTextTokens:  max(u.InputTokenDetails.CachedTokens-cachedAudio, 0),
		InputTextTokens:   max(u.InputTokens-inputAudio, 0),
		OutputTextTokens:  max(u.OutputTokens-outputAudio, 0),
		TotalTokens:       u.TotalTokens,
		Source:            modality.TokenCountSourceProviderReported,
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = u.InputTokens + u.OutputTokens
	}
	return usage
}

func errMalformedRealtimeEvent() error {
	return invalidResponse("sent a realtime event that could not be decoded.")
}
