package audiohelper

import (
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// ErrorEvent reports err to the client.
func ErrorEvent(err error) modality.AudioServerEvent {
	reported := apierror.From(err)
	return modality.AudioServerEvent{
		Type: modality.AudioServerEventError,
		Error: &modality.AudioError{
			Type:    reported.Type,
			Code:    reported.Code,
			Message: reported.Message,
			Param:   reported.Param,
		},
	}
}

// The session contract has an event for a completed response only. Any other end
// is reported as an error event that names the response, so that no client takes
// it for a completed one. The functions below are the only place that knows this.

// ResponseFailed ends a response that broke with err.
func ResponseFailed(responseID string, err error) modality.AudioServerEvent {
	event := ErrorEvent(err)
	event.ResponseID = responseID
	return event
}

// ResponseCancelled ends a response that was stopped before it was complete.
func ResponseCancelled(responseID, reason string) modality.AudioServerEvent {
	return responseEnded(responseID, "response_cancelled", reason, "The response was cancelled.")
}

// ResponseIncomplete ends a response that the model could not finish.
func ResponseIncomplete(responseID, reason string) modality.AudioServerEvent {
	return responseEnded(responseID, "response_incomplete", reason, "The response ended before it was complete.")
}

func responseEnded(responseID, kind, reason, message string) modality.AudioServerEvent {
	if reason == "" {
		reason = kind
	}
	return modality.AudioServerEvent{
		Type:       modality.AudioServerEventError,
		ResponseID: responseID,
		Error:      &modality.AudioError{Type: kind, Code: reason, Message: message},
	}
}

// DecodeAudio returns the audio of an input_audio.append event.
func DecodeAudio(encoded string) ([]byte, error) {
	pcm, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, apierror.InvalidRequest("invalid_audio", "audio", "Audio payload must be valid base64.")
	}
	if len(pcm) == 0 {
		return nil, apierror.InvalidRequest("missing_audio", "audio", "Audio payload must not be empty.")
	}
	return pcm, nil
}

// InputText returns the text of an input_text event.
func InputText(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", apierror.InvalidRequest("missing_text", "text", "Input text must not be empty.")
	}
	return text, nil
}

// ErrNothingToCommit refuses input_audio.commit without new audio.
func ErrNothingToCommit() error {
	return apierror.InvalidRequest("missing_audio", "audio", "No buffered audio is available to commit.")
}

// ErrNoInput refuses response.create without input.
func ErrNoInput() error {
	return apierror.InvalidRequest("missing_turn_input", "", "No pending audio or text input is available for response generation.")
}

// ErrResponseInProgress refuses response.create while a response is running.
func ErrResponseInProgress() error {
	return apierror.NewError(http.StatusConflict, "conflict_error", "response_in_progress", "", "Audio session is already generating a response.")
}

// ErrUnknownEvent refuses an event type outside the contract.
func ErrUnknownEvent() error {
	return apierror.InvalidRequest("unknown_event_type", "type", "Unknown audio client event type.")
}

// ErrSessionClosed refuses events after the end of the session.
func ErrSessionClosed() error {
	return apierror.NewError(http.StatusGone, "invalid_request_error", "session_closed", "", "Audio session is closed.")
}
