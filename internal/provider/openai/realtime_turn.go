package openai

import (
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/audiohelper"
)

// responsePhase is how far the current response has come.
type responsePhase int

const (
	noResponse        responsePhase = iota
	responseRequested               // OpenAI has not confirmed it yet
	responseRunning
)

// realtimeTurn tracks what OpenAI has been told and what it still owes. It keeps
// the session from sending what OpenAI would refuse: a commit without new audio,
// or a request for a response while another one is running.
//
// Commands change it when they are sent, so clients need not wait until OpenAI
// confirms them. OpenAI answers commands in order, and refused takes back the
// ones that it does not accept.
type realtimeTurn struct {
	detection  string   // the turn detection mode that OpenAI has accepted
	updates    []string // the modes it has yet to accept; "" keeps the mode
	appended   bool     // audio was sent after the last commit
	unanswered int      // committed input without a response
	text       string   // goes with the next request
	phase      responsePhase
	responseID string // set while a response is running
	abandoned  int    // requests that were cancelled before OpenAI confirmed them
}

// update records a change of the session. A nil detection keeps the mode.
func (t *realtimeTurn) update(detection *modality.TurnDetectionConfig) {
	mode := ""
	if detection != nil {
		mode = detection.Mode
	}
	t.updates = append(t.updates, mode)
}

// updated records the answer to the oldest update.
func (t *realtimeTurn) updated(accepted bool) {
	if len(t.updates) == 0 {
		return
	}
	if mode := t.updates[0]; accepted && mode != "" {
		t.detection = mode
	}
	t.updates = t.updates[1:]
}

// manual reports whether the client decides when a turn ends.
func (t *realtimeTurn) manual() bool {
	for _, mode := range slices.Backward(t.updates) {
		if mode != "" {
			return mode == modality.TurnDetectionManual
		}
	}
	return t.detection == modality.TurnDetectionManual
}

// commit reports whether the audio needs a commit. When OpenAI detects turns, it
// commits by itself as soon as the speaker pauses.
func (t *realtimeTurn) commit() (bool, error) {
	if !t.appended {
		return false, audiohelper.ErrNothingToCommit()
	}
	if !t.manual() {
		return false, nil
	}
	t.appended = false
	t.unanswered++
	return true, nil
}

// committed records that OpenAI has committed audio. In manual mode this only
// confirms a command, and newer audio may be waiting already.
func (t *realtimeTurn) committed() {
	if !t.manual() {
		t.appended = false
	}
}

// request starts a response to all input so far. It returns what OpenAI has to
// get first: whether audio needs a commit, and the text.
func (t *realtimeTurn) request() (commit bool, text string, err error) {
	if t.phase != noResponse {
		return false, "", audiohelper.ErrResponseInProgress()
	}
	if !t.appended && t.unanswered == 0 && t.text == "" {
		return false, "", audiohelper.ErrNoInput()
	}
	if t.manual() {
		commit, t.appended = t.appended, false
	}
	text = t.text
	t.text, t.unanswered, t.phase = "", 0, responseRequested
	return commit, text, nil
}

// created records that response id is running. When OpenAI detects turns, it also
// starts responses that nobody requested.
func (t *realtimeTurn) created(id string) {
	if t.abandoned > 0 {
		t.abandoned--
		return
	}
	t.phase, t.responseID = responseRunning, id
}

// ended records the end of response id. The end of an abandoned response, which
// may come while the next one is running, changes nothing.
func (t *realtimeTurn) ended(id string, completed bool) {
	switch {
	case t.phase != responseRunning || t.responseID != id:
	case completed:
		t.phase, t.responseID = noResponse, ""
	default:
		t.stop()
	}
}

// cancel records that the client gave up on response id, or on the current one if
// id is empty.
func (t *realtimeTurn) cancel(id string) {
	if t.phase == noResponse || id != "" && id != t.responseID {
		return
	}
	if t.phase == responseRequested {
		t.abandoned++
	}
	t.stop()
}

// refused takes back a command that OpenAI answered with an error. The command
// is empty if OpenAI did not name it. It reports whether that was a request for a
// response.
func (t *realtimeTurn) refused(command string) (response bool) {
	switch command {
	case commandUpdateSession:
		t.updated(false)
	case commandCommitAudio:
		t.unanswered = max(t.unanswered-1, 0)
	case commandCreateResponse, "":
		if command != "" && t.abandoned > 0 {
			t.abandoned--
			return true
		}
		if t.phase == responseRequested {
			t.stop()
			return true
		}
	}
	return false
}

// stop ends a response that did not complete. Its input is still part of the
// conversation, so the client may request another response to it.
func (t *realtimeTurn) stop() {
	t.phase, t.responseID = noResponse, ""
	t.unanswered++
}
