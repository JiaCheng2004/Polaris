package openai

import (
	"reflect"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func manualTurn() *realtimeTurn { return &realtimeTurn{detection: modality.TurnDetectionManual} }

func detection(mode string) *modality.TurnDetectionConfig {
	return &modality.TurnDetectionConfig{Mode: mode}
}

// mustRequest requests a response that has to be possible.
func mustRequest(t *testing.T, turn *realtimeTurn) {
	t.Helper()
	if _, _, err := turn.request(); err != nil {
		t.Fatalf("request() = %v for %+v", err, *turn)
	}
}

func expectNoInput(t *testing.T, turn *realtimeTurn) {
	t.Helper()
	if _, _, err := turn.request(); apiErrorCode(err) != "missing_turn_input" {
		t.Fatalf("request() = %v for %+v, want missing_turn_input", err, *turn)
	}
}

func TestTurnCommitsNewAudioOnce(t *testing.T) {
	turn := manualTurn()
	for range 2 {
		if commit, err := turn.commit(); commit || apiErrorCode(err) != "missing_audio" {
			t.Fatalf("commit() without new audio = %t, %v", commit, err)
		}
		turn.appended = true
		if commit, err := turn.commit(); !commit || err != nil {
			t.Fatalf("commit() with new audio = %t, %v", commit, err)
		}
	}
	if turn.unanswered != 2 {
		t.Fatalf("unanswered = %d, want 2", turn.unanswered)
	}
}

func TestTurnLeavesCommitsToVoiceDetection(t *testing.T) {
	turn := &realtimeTurn{detection: modality.TurnDetectionServerVAD}
	if _, err := turn.commit(); apiErrorCode(err) != "missing_audio" {
		t.Fatalf("commit() without audio = %v", err)
	}
	turn.appended = true
	if commit, err := turn.commit(); commit || err != nil || !turn.appended {
		t.Fatalf("commit() = %t, %v (%+v)", commit, err, *turn)
	}
	turn.committed()
	if turn.appended {
		t.Fatal("the audio is still waiting after OpenAI committed it")
	}

	turn = manualTurn()
	turn.appended = true
	turn.committed()
	if !turn.appended {
		t.Fatal("the confirmation of a commit forgot newer audio")
	}
}

func TestTurnRequest(t *testing.T) {
	const manual, automatic = modality.TurnDetectionManual, modality.TurnDetectionServerVAD
	for _, test := range []struct {
		name       string
		turn       realtimeTurn
		wantCommit bool
		wantText   string
		wantErr    string
	}{
		{"nothing said", realtimeTurn{detection: manual}, false, "", "missing_turn_input"},
		{"audio without a commit", realtimeTurn{detection: manual, appended: true}, true, "", ""},
		{"committed audio", realtimeTurn{detection: manual, unanswered: 1}, false, "", ""},
		{"text", realtimeTurn{detection: manual, text: "hello"}, false, "hello", ""},
		{"everything", realtimeTurn{detection: manual, appended: true, unanswered: 1, text: "hello"}, true, "hello", ""},
		{"voice detection commits by itself", realtimeTurn{detection: automatic, appended: true}, false, "", ""},
		{"already requested", realtimeTurn{detection: manual, appended: true, phase: responseRequested}, false, "", "response_in_progress"},
		{"already running", realtimeTurn{detection: manual, text: "hello", phase: responseRunning, responseID: "a"}, false, "", "response_in_progress"},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := test.turn
			commit, text, err := test.turn.request()
			if commit != test.wantCommit || text != test.wantText || apiErrorCode(err) != test.wantErr {
				t.Fatalf("request() = %t, %q, %v", commit, text, err)
			}
			switch {
			case err != nil && !reflect.DeepEqual(test.turn, before):
				t.Fatalf("a refused request changed the turn to %+v", test.turn)
			case err == nil && (test.turn.phase != responseRequested || test.turn.unanswered != 0 || test.turn.text != "" || commit && test.turn.appended):
				t.Fatalf("turn = %+v", test.turn)
			}
		})
	}
}

func TestTurnInputSurvivesUnfinishedResponses(t *testing.T) {
	for name, stop := range map[string]func(*realtimeTurn){
		"failed":                 func(turn *realtimeTurn) { turn.created("a"); turn.ended("a", false) },
		"cancelled":              func(turn *realtimeTurn) { turn.created("a"); turn.cancel("") },
		"cancelled by name":      func(turn *realtimeTurn) { turn.created("a"); turn.cancel("a") },
		"cancelled early":        func(turn *realtimeTurn) { turn.cancel("") },
		"refused":                func(turn *realtimeTurn) { turn.refused(commandCreateResponse) },
		"refused without a name": func(turn *realtimeTurn) { turn.refused("") },
	} {
		t.Run(name, func(t *testing.T) {
			turn := manualTurn()
			turn.text = "hello"
			mustRequest(t, turn)
			stop(turn)
			mustRequest(t, turn)
		})
	}
}

func TestTurnCompletedResponseAnswersItsInputOnly(t *testing.T) {
	turn := manualTurn()
	turn.text = "hello"
	mustRequest(t, turn)
	turn.created("a")
	turn.ended("a", true)
	expectNoInput(t, turn)

	turn.text = "hello"
	mustRequest(t, turn)
	turn.created("b")
	turn.appended = true
	if commit, err := turn.commit(); !commit || err != nil {
		t.Fatalf("commit() during a response = %t, %v", commit, err)
	}
	turn.ended("b", true)
	mustRequest(t, turn)
}

// The confirmation and the end of a cancelled response arrive while the next one
// is on its way, and must not be taken for its own.
func TestTurnIgnoresAbandonedResponses(t *testing.T) {
	turn := manualTurn()
	turn.text = "one"
	for range 2 {
		mustRequest(t, turn)
		turn.cancel("")
	}
	mustRequest(t, turn)
	for _, id := range []string{"a", "b"} {
		turn.created(id)
		turn.cancel(id)
		if turn.phase != responseRequested {
			t.Fatalf("response %s was taken for the third one: %+v", id, *turn)
		}
		turn.ended(id, false)
	}
	turn.created("c")
	turn.ended("b", false)
	turn.refused(commandCreateResponse)
	if turn.phase != responseRunning || turn.responseID != "c" || turn.unanswered != 0 {
		t.Fatalf("turn = %+v", *turn)
	}
	turn.ended("c", true)
	expectNoInput(t, turn)
}

func TestTurnAbandonedRequestsCanBeRefusedToo(t *testing.T) {
	turn := manualTurn()
	turn.text = "one"
	mustRequest(t, turn)
	turn.cancel("")
	mustRequest(t, turn)
	turn.refused(commandCreateResponse)
	if turn.phase != responseRequested || turn.abandoned != 0 {
		t.Fatalf("turn = %+v", *turn)
	}
	turn.created("b")
	if turn.responseID != "b" {
		t.Fatalf("turn = %+v", *turn)
	}
}

// Callers count the responses that are still to come, so they have to know when
// one of them will not.
func TestTurnTellsRefusedRequests(t *testing.T) {
	for _, test := range []struct {
		name    string
		turn    realtimeTurn
		command string
		want    bool
	}{
		{"request", realtimeTurn{phase: responseRequested}, commandCreateResponse, true},
		{"command without a name", realtimeTurn{phase: responseRequested}, "", true},
		{"cancelled request", realtimeTurn{abandoned: 1}, commandCreateResponse, true},
		{"voice detection was faster", realtimeTurn{phase: responseRunning, responseID: "a"}, commandCreateResponse, false},
		{"commit", realtimeTurn{phase: responseRequested, unanswered: 1}, commandCommitAudio, false},
		{"update", realtimeTurn{phase: responseRequested, updates: []string{""}}, commandUpdateSession, false},
		{"nothing requested", realtimeTurn{}, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.turn.refused(test.command); got != test.want {
				t.Fatalf("refused() = %t, turn = %+v", got, test.turn)
			}
		})
	}
}

func TestTurnTakesBackRefusedCommits(t *testing.T) {
	turn := manualTurn()
	turn.appended = true
	_, _ = turn.commit()
	turn.refused(commandCommitAudio)
	expectNoInput(t, turn)

	// The utterance before the refused one still waits for an answer.
	for range 2 {
		turn.appended = true
		_, _ = turn.commit()
	}
	turn.refused(commandCommitAudio)
	mustRequest(t, turn)
	turn.refused(commandCommitAudio)
	if turn.unanswered != 0 {
		t.Fatalf("turn = %+v", *turn)
	}
}

func TestTurnFollowsTheDetectionThatOpenAIAccepts(t *testing.T) {
	const manual, automatic = modality.TurnDetectionManual, modality.TurnDetectionServerVAD
	turn := &realtimeTurn{}
	expect := func(want bool) {
		t.Helper()
		if turn.manual() != want {
			t.Fatalf("manual() = %t, want %t for %+v", !want, want, *turn)
		}
	}
	turn.update(detection(manual))
	expect(true)
	turn.updated(true)
	expect(true)

	// The client may rely on an update before OpenAI confirms it.
	turn.update(detection(automatic))
	turn.update(nil)
	expect(false)
	turn.refused(commandUpdateSession)
	expect(true)
	turn.updated(true)
	expect(true)

	turn.update(nil)
	turn.update(detection(automatic))
	turn.refused(commandUpdateSession)
	expect(false)
	turn.updated(true)
	expect(false)

	turn.updated(false)
	expect(false)
}
