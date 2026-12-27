package openai

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/audiohelper"
)

const (
	sessionUpdated  = modality.AudioServerEventSessionUpdated
	audioCommitted  = modality.AudioServerEventInputAudioCommitted
	responseCreated = modality.AudioServerEventResponseCreated
	textDelta       = modality.AudioServerEventResponseTextDelta
	audioDelta      = modality.AudioServerEventResponseAudioDelta
	completed       = modality.AudioServerEventResponseCompleted
	failed          = modality.AudioServerEventError
)

// speech returns client audio. OpenAI accepts commits of 100 ms and more.
func speech(milliseconds int) []byte { return ramp(16 * milliseconds) }

// begin returns a session in which the response to a text has just started.
func begin(t *testing.T, cfg *modality.AudioSessionConfig) (*realtimeClient, *fakeRealtime) {
	t.Helper()
	return beginIn(t.Context(), t, cfg)
}

func beginIn(ctx context.Context, t *testing.T, cfg *modality.AudioSessionConfig) (*realtimeClient, *fakeRealtime) {
	t.Helper()
	fake := startFakeRealtime(t)
	client := connectRealtime(t, ctx, fake.baseURL, cfg)
	client.send(textInput("hello"), responseCreate)
	client.expect(sessionUpdated, responseCreated)
	for _, command := range []string{"session.update", "conversation.item.create", "response.create"} {
		fake.next(command)
	}
	return client, fake
}

func expectNoRefusals(t *testing.T, fake *fakeRealtime) {
	t.Helper()
	if refusals := fake.refused(); len(refusals) > 0 {
		t.Fatalf("OpenAI refused %q", refusals)
	}
}

func TestRealtimeOpensTheSessionWithTheFirstInput(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, &modality.AudioSessionConfig{
		Model: "openai/gpt-realtime-2.1", Voice: "nova", Instructions: "Be brief.", MaxOutputTokens: 500,
	})
	client.send(textInput(" Say hi. "))
	if dials := fake.dialed(); dials != 0 {
		t.Fatalf("%d connections before the first request", dials)
	}
	client.send(responseCreate)

	for _, want := range []string{
		`{"event_id":"session.open","session":{` +
			`"audio":{"input":{"format":{"rate":24000,"type":"audio/pcm"},"turn_detection":null},"output":{"format":{"type":"audio/pcm"},"voice":"nova"}},` +
			`"instructions":"Be brief.","max_output_tokens":500,"model":"gpt-realtime-2.1","output_modalities":["audio"],"type":"realtime"},"type":"session.update"}`,
		`{"event_id":"conversation.item.create#1","item":{"content":[{"text":"Say hi.","type":"input_text"}],"role":"user","type":"message"},"type":"conversation.item.create"}`,
		`{"event_id":"response.create#2","response":{"conversation":"auto","output_modalities":["audio"]},"type":"response.create"}`,
	} {
		if got := toJSON(t, <-fake.commands); got != want {
			t.Errorf("command = %s\nwant      %s", got, want)
		}
	}
	client.expect(sessionUpdated, responseCreated)
	expectNoRefusals(t, fake)

	request := fake.request
	if request.URL.Path != "/v1/realtime" || request.URL.RawQuery != "model=gpt-realtime-2.1" {
		t.Errorf("address = %s", request.URL)
	}
	if got := request.Header.Get("Authorization"); got != "Bearer sk-openai" {
		t.Errorf("Authorization = %q", got)
	}
	if got := request.Header.Get("OpenAI-Beta"); got != "" {
		t.Errorf("OpenAI-Beta = %q, which selects the retired protocol", got)
	}
	if dials := fake.dialed(); dials != 1 {
		t.Errorf("%d connections", dials)
	}
}

func TestRealtimeLeavesUnsetSettingsToOpenAI(t *testing.T) {
	for _, test := range []struct {
		name string
		cfg  *modality.AudioSessionConfig
		want string
	}{
		{"defaults", nil,
			`"audio":{"input":{"format":{"rate":24000,"type":"audio/pcm"},"turn_detection":null},"output":{"format":{"type":"audio/pcm"}}},"model"`},
		{"output up to the model's maximum", &modality.AudioSessionConfig{MaxOutputTokens: 32000}, `"output":{"format":{"type":"audio/pcm"}}},"model"`},
		{"voice detection without durations", &modality.AudioSessionConfig{TurnDetection: voiceDetection},
			`"turn_detection":{"create_response":true,"interrupt_response":true,"type":"server_vad"}`},
		{"voice detection with durations", &modality.AudioSessionConfig{TurnDetection: &modality.TurnDetectionConfig{Mode: "server_vad", SilenceMS: 400, PrefixPaddingMS: 200}},
			`"turn_detection":{"create_response":true,"interrupt_response":true,"prefix_padding_ms":200,"silence_duration_ms":400,"type":"server_vad"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := startFakeRealtime(t)
			client := connectRealtime(t, t.Context(), fake.baseURL, test.cfg)
			client.send(audioInput(speech(20)))
			if got := toJSON(t, fake.next("session.update")); !strings.Contains(got, test.want) || strings.Contains(got, "instructions") || strings.Contains(got, "voice\"") {
				t.Fatalf("command = %s\nwant it to contain %s", got, test.want)
			}
		})
	}
}

func TestRealtimeUpdatesSendOnlyWhatChanges(t *testing.T) {
	client, fake := begin(t, &modality.AudioSessionConfig{Voice: "nova", Instructions: "Be brief."})
	for number, test := range []struct {
		update modality.AudioSessionConfig
		want   string
	}{
		{modality.AudioSessionConfig{Instructions: " Be kind. "}, `{"instructions":"Be kind.","type":"realtime"}`},
		{modality.AudioSessionConfig{Voice: "coral"}, `{"audio":{"output":{"voice":"coral"}},"type":"realtime"}`},
		{modality.AudioSessionConfig{TurnDetection: &modality.TurnDetectionConfig{Mode: "server_vad", SilenceMS: 300}},
			`{"audio":{"input":{"turn_detection":{"create_response":true,"interrupt_response":true,"silence_duration_ms":300,"type":"server_vad"}}},"type":"realtime"}`},
		{modality.AudioSessionConfig{TurnDetection: &modality.TurnDetectionConfig{}}, `{"audio":{"input":{"turn_detection":null}},"type":"realtime"}`},
		{modality.AudioSessionConfig{}, `{"type":"realtime"}`},
	} {
		client.send(sessionUpdate(test.update))
		client.expect(sessionUpdated)
		if got := toJSON(t, fake.next("session.update")["session"]); got != test.want {
			t.Errorf("update %d = %s\nwant       %s", number, got, test.want)
		}
	}
	client.send(modality.AudioClientEvent{Type: modality.AudioClientEventSessionUpdate})
	client.refused(sessionUpdate(modality.AudioSessionConfig{Model: "another", Voice: "alloy"}), "model_immutable")
	fake.idle()
	expectNoRefusals(t, fake)
}

func TestRealtimeUpdatesBeforeTheFirstInputNeedNoConnection(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, &modality.AudioSessionConfig{Voice: "nova", Instructions: "Be brief."})
	client.send(sessionUpdate(modality.AudioSessionConfig{Instructions: "Be kind."}))
	client.expect(sessionUpdated)
	client.refused(sessionUpdate(modality.AudioSessionConfig{Voice: "coral", SampleRateHz: 8000}), "unsupported_sample_rate")
	if dials := fake.dialed(); dials != 0 {
		t.Fatalf("%d connections for an update", dials)
	}
	client.send(textInput("hello"), responseCreate)
	opening := toJSON(t, fake.next("session.update"))
	if !strings.Contains(opening, `"instructions":"Be kind."`) || !strings.Contains(opening, `"voice":"nova"`) {
		t.Fatalf("command = %s", opening)
	}
}

func TestRealtimeStreamsAResponse(t *testing.T) {
	client, fake := begin(t, nil)
	fake.speak(ramp(6))
	for _, event := range []wireEvent{
		{"type": "response.output_audio_transcript.delta", "delta": "Hi"},
		{"type": "response.output_audio_transcript.delta", "delta": " there"},
		{"type": "response.output_audio_transcript.done", "transcript": "Hi there"},
		{"type": "response.output_audio.done"},
		{"type": "response.output_text.delta", "delta": "Hi"},
		{"type": "response.output_text.delta", "delta": "\n there "},
		{"type": "response.output_text.done", "text": "Hi\n there "},
	} {
		fake.emit(event)
	}
	fake.finish(nil)

	for number, want := range []modality.AudioServerEvent{
		{Type: audioDelta},
		{Type: modality.AudioServerEventResponseTranscriptDelta, Transcript: "Hi"},
		{Type: modality.AudioServerEventResponseTranscriptDelta, Transcript: " there"},
		{Type: modality.AudioServerEventResponseTranscriptDone, Transcript: "Hi there"},
		{Type: modality.AudioServerEventResponseAudioDone},
		{Type: textDelta, Text: "Hi"},
		{Type: textDelta, Text: "\n there "},
		{Type: modality.AudioServerEventResponseTextDone, Text: "Hi\n there "},
		{Type: completed, Usage: &modality.AudioUsage{
			InputAudioTokens: 6, InputTextTokens: 4, CachedAudioTokens: 1, CachedTextTokens: 1,
			OutputAudioTokens: 4, OutputTextTokens: 3, TotalTokens: 17, Source: modality.TokenCountSourceProviderReported,
		}},
	} {
		got := client.next()
		if want.EventID = fmt.Sprintf("evt_%06d", number+3); got.EventID != want.EventID || got.ResponseID != "resp_1" {
			t.Errorf("event = %+v, want %s of resp_1", got, want.EventID)
		}
		if got.Type == audioDelta {
			if pcm := decodeBase64(t, got.Audio); len(pcm) != 8 {
				t.Errorf("6 samples at 24 kHz became %d bytes at 16 kHz", len(pcm))
			}
			got.Audio = ""
		}
		want.ResponseID = "resp_1"
		if toJSON(t, got) != toJSON(t, want) {
			t.Errorf("event = %s\nwant    %s", toJSON(t, got), toJSON(t, want))
		}
	}
}

func TestRealtimeAnswersCommittedAudio(t *testing.T) {
	for name, wait := range map[string]bool{"waits for the commit": true, "sends everything at once": false} {
		t.Run("client "+name, func(t *testing.T) {
			fake := startFakeRealtime(t)
			client := connectRealtime(t, t.Context(), fake.baseURL, nil)
			for turn := range 3 {
				client.send(audioInput(speech(60)), audioInput(speech(60)), audioCommit)
				if wait {
					if turn == 0 {
						client.expect(sessionUpdated)
					}
					client.expect(audioCommitted)
				}
				client.send(responseCreate)
				if !wait {
					if turn == 0 {
						client.expect(sessionUpdated)
					}
					client.expect(audioCommitted)
				}
				client.expect(responseCreated)
				fake.finish(nil)
				client.expect(completed)
			}
			client.refused(responseCreate, "missing_turn_input")
			expectNoRefusals(t, fake)
		})
	}
}

func TestRealtimeCommitsPendingAudioWithTheRequest(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, nil)
	client.send(audioInput(speech(100)), textInput("What did I say?"), responseCreate)
	for _, command := range []string{"session.update", "input_audio_buffer.append", "input_audio_buffer.commit", "conversation.item.create", "response.create"} {
		fake.next(command)
	}
	client.expect(sessionUpdated, audioCommitted, responseCreated)
	expectNoRefusals(t, fake)
}

func TestRealtimeCommitsNeedNewAudio(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, nil)
	client.refused(audioCommit, "missing_audio")
	client.refused(responseCreate, "missing_turn_input")
	client.refused(audioInput(nil), "missing_audio")
	client.refused(modality.AudioClientEvent{Type: modality.AudioClientEventInputAudioAppend, Audio: "%"}, "invalid_audio")
	client.refused(textInput(" "), "missing_text")
	client.refused(modality.AudioClientEvent{Type: "dance"}, "unknown_event_type")
	client.send(audioInput([]byte{1})) // half a sample
	client.refused(audioCommit, "missing_audio")
	if dials := fake.dialed(); dials != 0 {
		t.Fatalf("%d connections without input", dials)
	}

	client.send(audioInput(speech(100)), audioCommit)
	client.refused(audioCommit, "missing_audio")
	client.expect(sessionUpdated, audioCommitted)
	client.refused(audioCommit, "missing_audio")
	client.send(responseCreate)
	client.expect(responseCreated)
	expectNoRefusals(t, fake)
}

func TestRealtimeReportsRefusedCommits(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, nil)
	client.send(audioInput(speech(20)), audioCommit)
	event := client.expect(sessionUpdated, failed)[1]
	if event.Error.Type != "invalid_request_error" || event.Error.Code != "input_audio_buffer_commit_empty" || event.Error.Message == "" || event.ResponseID != "" || event.ResponseRefused {
		t.Fatalf("event = %s", toJSON(t, event))
	}
	client.refused(responseCreate, "missing_turn_input")
	client.send(audioInput(speech(100)), audioCommit, responseCreate)
	client.expect(audioCommitted, responseCreated)
}

func TestRealtimeReportsRefusedRequests(t *testing.T) {
	client, fake := begin(t, nil)
	fake.finish(nil)
	client.expect(completed)
	speak := func(voice string) {
		fake.mu.Lock()
		fake.spoken = voice
		fake.mu.Unlock()
	}
	speak("coral")
	client.send(textInput("Are you still there?"), responseCreate)
	event := client.expect(failed)[0]
	if event.Error.Code != "cannot_update_voice" || event.ResponseID != "" || !event.ResponseRefused {
		t.Fatalf("event = %s", toJSON(t, event))
	}
	speak("")
	client.send(responseCreate)
	client.expect(responseCreated)
}

func TestRealtimeRunsOneResponseAtATime(t *testing.T) {
	client, fake := begin(t, nil)
	client.send(audioInput(speech(100)), audioCommit)
	client.expect(audioCommitted)
	client.refused(responseCreate, "response_in_progress")
	fake.finish(nil)
	client.expect(completed)
	client.send(responseCreate)
	client.expect(responseCreated)
	client.refused(responseCreate, "response_in_progress")
	fake.finish(nil)
	client.expect(completed)
	client.refused(responseCreate, "missing_turn_input")
	expectNoRefusals(t, fake)
}

func TestRealtimeReportsHowResponsesEnd(t *testing.T) {
	for _, test := range []struct {
		name               string
		response           wireEvent
		wantType           string
		wantKind, wantCode string
	}{
		{"completed", wireEvent{}, completed, "", ""},
		{"failed", wireEvent{"status": "failed", "status_details": wireEvent{"type": "failed", "error": wireEvent{"type": "server_error", "code": "server_error", "message": "node 7 is down"}}},
			failed, "provider_error", "provider_server_error"},
		{"cut off", wireEvent{"status": "incomplete", "status_details": wireEvent{"type": "incomplete", "reason": "max_output_tokens"}},
			failed, "response_incomplete", "max_output_tokens"},
		{"filtered", wireEvent{"status": "incomplete", "status_details": wireEvent{"type": "incomplete", "reason": "content_filter"}},
			failed, "response_incomplete", "content_filter"},
		{"cancelled", wireEvent{"status": "cancelled", "status_details": wireEvent{"type": "cancelled", "reason": "turn_detected"}},
			failed, "response_cancelled", "turn_detected"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, fake := begin(t, nil)
			fake.finish(test.response)
			event := client.next()
			if event.Type != test.wantType || event.ResponseID != "resp_1" {
				t.Fatalf("event = %s", toJSON(t, event))
			}
			if event.Usage == nil || event.Usage.TotalTokens != 17 {
				t.Errorf("usage = %+v", event.Usage)
			}
			if test.wantType == completed {
				client.refused(responseCreate, "missing_turn_input")
				return
			}
			if event.Error.Type != test.wantKind || event.Error.Code != test.wantCode || strings.Contains(event.Error.Message, "node 7") {
				t.Errorf("error = %+v", event.Error)
			}
			client.send(responseCreate)
			client.expect(responseCreated)
			expectNoRefusals(t, fake)
		})
	}
}

func TestRealtimeOverridesApplyToOneResponse(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, &modality.AudioSessionConfig{Voice: "nova", Instructions: "Be brief."})
	client.send(textInput("one"), modality.AudioClientEvent{
		Type:     modality.AudioClientEventResponseCreate,
		Response: &modality.AudioResponseConfig{Voice: " alloy ", Instructions: " Whisper. "},
	})
	client.expect(sessionUpdated, responseCreated)
	fake.finish(nil)
	client.expect(completed)
	client.send(textInput("two"), responseCreate)
	client.expect(responseCreated)

	fake.next("session.update")
	for _, want := range []string{
		`{"audio":{"output":{"voice":"alloy"}},"conversation":"auto","instructions":"Whisper.","output_modalities":["audio"]}`,
		`{"conversation":"auto","output_modalities":["audio"]}`,
	} {
		fake.next("conversation.item.create")
		if got := toJSON(t, fake.next("response.create")["response"]); got != want {
			t.Errorf("response = %s\nwant       %s", got, want)
		}
	}
	expectNoRefusals(t, fake)
}

// OpenAI keeps the voice of its first audio, which an override may have chosen.
func TestRealtimeKeepsTheVoiceThatOpenAISpokeWith(t *testing.T) {
	alloy := modality.AudioClientEvent{Type: modality.AudioClientEventResponseCreate, Response: &modality.AudioResponseConfig{Voice: "alloy"}}
	nova := modality.AudioClientEvent{Type: modality.AudioClientEventResponseCreate, Response: &modality.AudioResponseConfig{Voice: "nova"}}

	client, fake := begin(t, &modality.AudioSessionConfig{Voice: "nova"})
	fake.finish(nil) // without audio, so the voice may still change
	client.expect(completed)
	client.send(sessionUpdate(modality.AudioSessionConfig{Voice: "coral"}), textInput("one"), alloy)
	client.expect(sessionUpdated, responseCreated)
	fake.speak(ramp(6))
	client.expect(audioDelta)
	fake.finish(nil)
	client.expect(completed)

	client.refused(sessionUpdate(modality.AudioSessionConfig{Voice: "nova"}), "voice_immutable")
	client.send(textInput("two"))
	client.refused(nova, "voice_immutable")
	client.send(sessionUpdate(modality.AudioSessionConfig{Voice: "alloy", Instructions: "Be kind."}))
	client.expect(sessionUpdated)
	for _, create := range []modality.AudioClientEvent{responseCreate, alloy} {
		client.send(textInput("two"), create)
		client.expect(responseCreated)
		fake.finish(nil)
		client.expect(completed)
	}
	expectNoRefusals(t, fake)
}

func TestRealtimeCancelsARunningResponse(t *testing.T) {
	for name, cancel := range map[string]modality.AudioClientEvent{
		"any":   responseCancel,
		"named": {Type: modality.AudioClientEventResponseCancel, ResponseID: "resp_1"},
	} {
		t.Run(name, func(t *testing.T) {
			client, fake := begin(t, nil)
			fake.emit(wireEvent{"type": "response.output_text.delta", "delta": "Hi"})
			client.expect(textDelta)
			client.send(cancel, responseCreate) // the same input again
			event := client.expect(failed, responseCreated)[0]
			if event.ResponseID != "resp_1" || event.Error.Type != "response_cancelled" || event.Error.Code != "client_cancelled" || event.Usage == nil {
				t.Fatalf("event = %s", toJSON(t, event))
			}
			fake.finish(nil)
			client.expect(completed)
			client.refused(responseCreate, "missing_turn_input")
			expectNoRefusals(t, fake)
		})
	}
}

// Here the client is faster than OpenAI, which confirms a response only after it
// was cancelled and the next one requested.
func TestRealtimeCancelsAResponseBeforeItStarts(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, nil)
	fake.busy.Lock()
	client.send(textInput("one"), responseCreate, responseCancel, textInput("two"), responseCreate)
	client.refused(responseCreate, "response_in_progress")
	fake.busy.Unlock()

	events := client.expect(sessionUpdated, responseCreated, failed, responseCreated)
	if events[1].ResponseID != "resp_1" || events[2].ResponseID != "resp_1" || events[2].Error.Type != "response_cancelled" || events[3].ResponseID != "resp_2" {
		t.Fatalf("events = %s", toJSON(t, events))
	}
	client.refused(responseCreate, "response_in_progress")
	fake.finish(nil)
	client.expect(completed)
	client.refused(responseCreate, "missing_turn_input")
	expectNoRefusals(t, fake)
}

func TestRealtimeCancelWithoutAResponse(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, nil)
	client.send(responseCancel)
	if dials := fake.dialed(); dials != 0 {
		t.Fatalf("%d connections to cancel nothing", dials)
	}

	client.send(textInput("hello"), responseCreate)
	client.expect(sessionUpdated, responseCreated)
	client.send(modality.AudioClientEvent{Type: modality.AudioClientEventResponseCancel, ResponseID: "resp_0"})
	fake.finish(nil)
	client.expect(completed)
	client.send(responseCancel, sessionUpdate(modality.AudioSessionConfig{Instructions: "Be kind."}))
	client.expect(sessionUpdated) // and no error, although OpenAI refused both cancellations
	if refusals := fake.refused(); !slices.Equal(refusals, []string{"response_cancel_not_active", "response_cancel_not_active"}) {
		t.Fatalf("refusals = %q", refusals)
	}
	client.refused(responseCreate, "missing_turn_input")
}

func TestRealtimeFollowsVoiceDetection(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, &modality.AudioSessionConfig{TurnDetection: voiceDetection})
	client.refused(audioCommit, "missing_audio")
	client.send(audioInput(speech(200)), audioCommit)
	client.expect(sessionUpdated)
	fake.next("session.update")
	fake.next("input_audio_buffer.append")
	fake.idle() // OpenAI commits by itself

	fake.hear()
	client.expect(audioCommitted, responseCreated)
	client.refused(audioCommit, "missing_audio")
	client.refused(responseCreate, "response_in_progress")

	client.send(audioInput(speech(200)))
	fake.next("input_audio_buffer.append")
	fake.finish(wireEvent{"status": "cancelled", "status_details": wireEvent{"type": "cancelled", "reason": "turn_detected"}})
	if event := client.next(); event.Error == nil || event.Error.Code != "turn_detected" || event.ResponseID != "resp_1" {
		t.Fatalf("event = %s", toJSON(t, event))
	}
	fake.hear()
	client.expect(audioCommitted, responseCreated)
	fake.finish(nil)
	client.expect(completed)

	client.send(textInput("And by text?"), responseCreate)
	client.expect(responseCreated)
	expectNoRefusals(t, fake)
}

func TestRealtimeSwitchesTurnDetection(t *testing.T) {
	client, fake := begin(t, nil)
	fake.finish(nil)
	client.expect(completed)

	// OpenAI refuses the update as a whole, so the client still ends its turns.
	client.send(sessionUpdate(modality.AudioSessionConfig{Voice: "unknown", TurnDetection: voiceDetection}))
	if event := client.next(); event.Error == nil || event.Error.Code != "invalid_value" {
		t.Fatalf("event = %s", toJSON(t, event))
	}
	client.send(audioInput(speech(100)), audioCommit)
	client.expect(audioCommitted)

	client.send(sessionUpdate(modality.AudioSessionConfig{TurnDetection: voiceDetection}), audioInput(speech(100)), audioCommit)
	client.expect(sessionUpdated)
	for _, command := range []string{"session.update", "input_audio_buffer.append", "input_audio_buffer.commit", "session.update", "input_audio_buffer.append"} {
		fake.next(command)
	}
	fake.idle()
	fake.hear()
	client.expect(audioCommitted, responseCreated)
}

func TestRealtimeEndsWhenOpenAIRefusesItsSettings(t *testing.T) {
	ctx, gate := executiontest.Record(t.Context())
	fake := startFakeRealtime(t)
	client := connectRealtime(t, ctx, fake.baseURL, &modality.AudioSessionConfig{Voice: "unknown", Instructions: "Never mention prices."})
	client.send(textInput("hello"))
	// The refusal can arrive while the request is still being written.
	if err := client.Send(responseCreate); err != nil && apiErrorCode(err) != "session_closed" {
		t.Fatalf("Send() = %v", err)
	}
	event := client.next()
	if event.Error == nil || event.Error.Type != "invalid_request_error" || event.Error.Code != "invalid_value" {
		t.Fatalf("event = %s", toJSON(t, event))
	}
	client.ended()
	client.refused(textInput("hello"), "session_closed")
	_ = client.Close()
	if outcome := gate.Only(t); outcome.Err != nil {
		t.Fatalf("outcome = %+v, want a success: the client chose the voice", outcome)
	}
}

// However the audio is cut, the other side hears what it would have heard in one
// piece.
func TestRealtimeResamplesStreams(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, nil)
	send := func(pcm []byte, size int) {
		for chunk := range slices.Chunk(pcm, size) {
			client.send(audioInput(chunk))
		}
		client.send(audioCommit)
	}
	utterance := speech(100)
	whole := audiohelper.NewResampler(16000, 24000).Resample(utterance)
	for _, size := range []int{len(utterance), 2, 7, 1001} {
		send(utterance, size)
		if size == len(utterance) {
			client.expect(sessionUpdated)
		}
		client.expect(audioCommitted)
		if !bytes.Equal(fake.utterance, whole) {
			t.Fatalf("audio in chunks of %d bytes sounds different (%d bytes, want %d)", size, len(fake.utterance), len(whole))
		}
	}

	reply := ramp(1201) // ends between two samples of the client's rate
	whole = audiohelper.NewResampler(24000, 16000).Resample(reply)
	for _, size := range []int{len(reply), 2, 7, 1001} {
		client.send(textInput("Say it."), responseCreate)
		client.expect(responseCreated)
		for chunk := range slices.Chunk(reply, size) {
			fake.speak(chunk)
		}
		fake.finish(nil)
		var heard []byte
		for event := client.next(); event.Type != completed; event = client.next() {
			if event.Type != audioDelta || event.Audio == "" {
				t.Fatalf("event = %s", toJSON(t, event))
			}
			heard = append(heard, decodeBase64(t, event.Audio)...)
		}
		if !bytes.Equal(heard, whole) {
			t.Fatalf("audio in chunks of %d bytes sounds different (%d bytes, want %d)", size, len(heard), len(whole))
		}
	}
}

func TestRealtimeResamplesShortAudio(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, nil)
	client.send(audioInput(ramp(4)), responseCreate)
	fake.next("session.update")
	if pcm := decodeBase64(t, fake.next("input_audio_buffer.append")["audio"].(string)); len(pcm) != 12 {
		t.Fatalf("4 samples at 16 kHz became %d bytes at 24 kHz", len(pcm))
	}
	fake.next("input_audio_buffer.commit")
	fake.next("response.create")
}

func TestRealtimeWorksWithoutAReader(t *testing.T) {
	client, fake := begin(t, nil)
	for range 1000 {
		fake.emit(wireEvent{"type": "response.output_text.delta", "delta": "word "})
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, event := range []modality.AudioClientEvent{
			audioInput(speech(100)), audioCommit, sessionUpdate(modality.AudioSessionConfig{Instructions: "Be kind."}),
			responseCancel, responseCreate, responseCancel, {Type: modality.AudioClientEventSessionClose},
		} {
			if err := client.Send(event); err != nil {
				t.Errorf("Send(%s) = %v", event.Type, err)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(realtimeTestTimeout):
		t.Fatal("a client that does not read blocks its own session")
	}
	client.refused(textInput("hello"), "session_closed")
}

// OpenAI waits for a slow client, so that the session need not store what it says.
func TestRealtimeKeepsPaceWithSlowReaders(t *testing.T) {
	client, fake := begin(t, nil)
	const deltas = 500
	for number := range deltas {
		fake.emit(wireEvent{"type": "response.output_text.delta", "delta": fmt.Sprint(number)})
	}
	fake.ping()
	fake.finish(nil)
	select {
	case <-fake.pongs:
		t.Fatalf("the session read %d events for a client that reads none", deltas)
	case <-time.After(100 * time.Millisecond):
	}
	for number := range deltas {
		if event := client.next(); event.Text != fmt.Sprint(number) || event.EventID != fmt.Sprintf("evt_%06d", number+3) {
			t.Fatalf("event %d = %s", number, toJSON(t, event))
		}
	}
	client.expect(completed)
	<-fake.pongs
}

func TestRealtimeConcurrentUse(t *testing.T) {
	fake := startFakeRealtime(t)
	client := connectRealtime(t, t.Context(), fake.baseURL, nil)
	expected := []string{"", "session_closed", "missing_audio", "missing_turn_input", "response_in_progress"}
	var users sync.WaitGroup
	var sent atomic.Int64
	for range 4 {
		for _, event := range []modality.AudioClientEvent{
			audioInput(speech(100)), audioCommit, textInput("hello"), responseCreate, responseCancel,
			sessionUpdate(modality.AudioSessionConfig{Instructions: "Be kind."}),
		} {
			users.Go(func() {
				for range 50 {
					if err := client.Send(event); !slices.Contains(expected, apiErrorCode(err)) {
						t.Errorf("Send(%s) = %v", event.Type, err)
					}
					if sent.Add(1) == 1000 {
						_ = client.Close()
					}
				}
			})
		}
	}
	for range client.Events() {
	}
	users.Wait()
	if refusals := slices.DeleteFunc(fake.refused(), func(code string) bool { return code == "response_cancel_not_active" }); len(refusals) > 0 {
		t.Errorf("OpenAI refused %q", refusals)
	}
}
