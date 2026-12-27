package audiohelper

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

func TestCascadeResponseReservesChatAndSynthesisBeforeDispatch(t *testing.T) {
	var calls atomic.Int32
	models := workingModels()
	models.chat = func(context.Context, *modality.ChatRequest) (*modality.ChatResponse, error) {
		calls.Add(1)
		return nil, errors.New("chat must not be dispatched")
	}
	ctx, cancel := execution.WithScope(context.Background(), 1, time.Minute, time.Minute)
	defer cancel()
	client := connectCascade(t, ctx, models)
	client.send(inputText("hello"))
	client.refused(createResponse(), "provider_attempt_budget_exhausted")
	if got := calls.Load(); got != 0 {
		t.Fatalf("chat calls = %d, want zero before an atomic reservation", got)
	}
}

func TestCascadeResponseSpendsReservedAttempts(t *testing.T) {
	var chatCalls, synthesisCalls atomic.Int32
	working := workingModels()
	models := working
	models.chat = func(ctx context.Context, request *modality.ChatRequest) (*modality.ChatResponse, error) {
		if err := execution.AcquireOutboundAttempt(ctx); err != nil {
			return nil, err
		}
		chatCalls.Add(1)
		return working.chat(ctx, request)
	}
	models.synthesize = func(ctx context.Context, request *modality.TTSRequest) (*modality.AudioResponse, error) {
		if err := execution.AcquireOutboundAttempt(ctx); err != nil {
			return nil, err
		}
		synthesisCalls.Add(1)
		return working.synthesize(ctx, request)
	}
	ctx, cancel := execution.WithScope(context.Background(), 2, time.Minute, time.Minute)
	defer cancel()
	client := connectCascade(t, ctx, models)
	// Every turn has a budget of its own.
	for turn := range int32(2) {
		client.send(inputText("hello"), createResponse())
		client.until(modality.AudioServerEventResponseCompleted)
		if chatCalls.Load() != turn+1 || synthesisCalls.Load() != turn+1 {
			t.Fatalf("after turn %d: chat calls = %d, synthesis calls = %d", turn, chatCalls.Load(), synthesisCalls.Load())
		}
	}
}

func TestCascadeAnswersText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		models := workingModels()
		models.synthesize = func(_ context.Context, request *modality.TTSRequest) (*modality.AudioResponse, error) {
			if request.Model != "provider/tts" || request.ResponseFormat != "pcm" || request.Input != "answer to hello" {
				t.Errorf("synthesis request = %+v", request)
			}
			// One and a half seconds at the synthesiser's rate.
			return &modality.AudioResponse{Data: make([]byte, 72000), ContentType: "audio/pcm"}, nil
		}
		client := connectCascade(t, t.Context(), models)
		client.send(inputText(" hello "), createResponse())
		events := client.until(modality.AudioServerEventResponseCompleted)

		if got, want := eventTypes(events), []string{
			"response.created",
			"response.text.delta", "response.text.done",
			"response.transcript.delta", "response.transcript.done",
			"response.audio.delta", "response.audio.delta", "response.audio.done",
			"response.completed",
		}; !slices.Equal(got, want) {
			t.Fatalf("events = %q, want %q", got, want)
		}
		var audio []byte
		for index, event := range events {
			if event.ResponseID != "resp_000001" || event.EventID != fmt.Sprintf("evt_%06d", index+1) {
				t.Fatalf("event %d = %+v", index, event)
			}
			if event.Type == modality.AudioServerEventResponseAudioDone && event.Audio != "" {
				t.Fatal("response.audio.done repeats the audio")
			}
			audio = append(audio, decodeAudio(t, event.Audio)...)
		}
		// The client hears the same second and a half at its own rate.
		if len(audio) != 48000 {
			t.Fatalf("%d bytes of audio, want 48000", len(audio))
		}
		if events[1].Text != "answer to hello" || events[2].Text != "answer to hello" || events[3].Transcript != "answer to hello" || events[4].Transcript != "answer to hello" {
			t.Fatalf("texts = %+v", events[1:5])
		}
		want := modality.AudioUsage{InputTextTokens: 20, CachedTextTokens: 4, OutputTextTokens: 5, TotalTokens: 25, OutputAudioSeconds: 1.5, Source: modality.TokenCountSourceProviderReported}
		if got := events[len(events)-1].Usage; got == nil || *got != want {
			t.Fatalf("usage = %+v, want %+v", got, want)
		}
		client.quiet()
	})
}

func TestCascadeAnswersSpeech(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var question atomic.Pointer[modality.ChatRequest]
		working := workingModels()
		models := working
		models.chat = recordingChat(&question)
		models.transcribe = func(ctx context.Context, request *modality.STTRequest) (*modality.TranscriptResponse, error) {
			if request.Model != "provider/stt" || request.ContentType != "audio/wav" || request.Filename != "input.wav" || len(request.File) != wavHeaderBytes+32000 {
				t.Errorf("transcription request = %+v with %d bytes", request.Model, len(request.File))
			}
			response, err := working.transcribe(ctx, request)
			response.Text = " " + response.Text + "\n"
			return response, err
		}
		client := connectCascade(t, t.Context(), models)
		pcm := speech(1)
		client.send(appendAudio(pcm[:10001]), appendAudio(pcm[10001:]), commitAudio())
		committed := client.next()
		if committed.Type != modality.AudioServerEventInputAudioCommitted || committed.Transcript != "utterance 1" {
			t.Fatalf("event = %+v", committed)
		}
		if committed.Usage == nil || *committed.Usage != (modality.AudioUsage{InputAudioSeconds: 1}) {
			t.Fatalf("usage = %+v, want one second of input", committed.Usage)
		}
		client.send(createResponse())
		client.until(modality.AudioServerEventResponseCompleted)
		if got := conversation(question.Load()); !slices.Equal(got, []string{"user: utterance 1"}) {
			t.Fatalf("messages = %q", got)
		}

		// A request for an answer ends the utterance, too.
		client.send(appendAudio(pcm), createResponse())
		client.until(modality.AudioServerEventResponseCompleted)
		if got := conversation(question.Load()); got[len(got)-1] != "user: utterance 1" || len(got) != 3 {
			t.Fatalf("messages = %q", got)
		}
	})
}

// A client may send commit and create back to back. Neither may keep the gateway
// from reading its next event.
func TestCascadeDoesNotBlockOnTranscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		working := workingModels()
		models := working
		models.transcribe = func(ctx context.Context, request *modality.STTRequest) (*modality.TranscriptResponse, error) {
			<-release
			return working.transcribe(ctx, request)
		}
		client := connectCascade(t, t.Context(), models)
		client.send(appendAudio(speech(1)), commitAudio(), createResponse())
		client.quiet()
		client.refused(createResponse(), "response_in_progress")
		close(release)
		events := client.until(modality.AudioServerEventResponseCompleted)
		if got := eventTypes(events)[:3]; !slices.Equal(got, []string{"input_audio.committed", "response.created", "response.text.delta"}) {
			t.Fatalf("events = %q", got)
		}
	})
}

func TestCascadeKeepsUtterancesInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var question atomic.Pointer[modality.ChatRequest]
		var running atomic.Int32
		working := workingModels()
		models := working
		models.chat = recordingChat(&question)
		models.transcribe = func(ctx context.Context, request *modality.STTRequest) (*modality.TranscriptResponse, error) {
			if running.Add(1) != 1 {
				t.Error("two transcriptions run at once")
			}
			defer running.Add(-1)
			response, err := working.transcribe(ctx, request)
			// Earlier utterances take longer.
			if response.Text == "utterance 1" {
				time.Sleep(3 * time.Second)
			}
			return response, err
		}
		client := connectCascade(t, t.Context(), models)
		for i := range int16(3) {
			client.send(appendAudio(speech(i+1)), commitAudio())
		}
		client.send(inputText("replaced"), inputText("written"), createResponse())
		events := client.until(modality.AudioServerEventResponseCompleted)
		for i := range 3 {
			if got, want := events[i].Transcript, fmt.Sprintf("utterance %d", i+1); got != want {
				t.Fatalf("event %d has transcript %q, want %q", i, got, want)
			}
		}
		if got, want := conversation(question.Load()), []string{"user: utterance 1", "user: utterance 2", "user: utterance 3", "user: written"}; !slices.Equal(got, want) {
			t.Fatalf("messages = %q, want %q", got, want)
		}
	})
}

func TestCascadeRefusesCommandsWithoutInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := connectCascade(t, t.Context(), workingModels())
		client.refused(createResponse(), "missing_turn_input")
		client.refused(commitAudio(), "missing_audio")
		client.refused(appendAudio(nil), "missing_audio")
		client.refused(modality.AudioClientEvent{Type: modality.AudioClientEventInputAudioAppend, Audio: "%%%"}, "invalid_audio")
		client.refused(inputText("  "), "missing_text")
		client.refused(modality.AudioClientEvent{Type: "response.rewind"}, "unknown_event_type")
		client.send(appendAudio([]byte{1}))
		client.refused(commitAudio(), "missing_audio")

		client.send(appendAudio(speech(1)), commitAudio())
		client.refused(commitAudio(), "missing_audio")
		client.until(modality.AudioServerEventInputAudioCommitted)
		client.send(createResponse())
		client.until(modality.AudioServerEventResponseCompleted)
		client.refused(createResponse(), "missing_turn_input")
		client.send(cancelResponse(""), modality.AudioClientEvent{Type: modality.AudioClientEventSessionUpdate})
		client.quiet()
	})
}

func TestCascadeFailedTranscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		working := workingModels()
		models := working
		models.transcribe = func(ctx context.Context, request *modality.STTRequest) (*modality.TranscriptResponse, error) {
			time.Sleep(time.Second)
			if response, err := working.transcribe(ctx, request); err != nil || response.Text != "utterance 1" {
				return response, err
			}
			return nil, apierror.NewError(429, "rate_limit_error", "provider_rate_limit", "", "Try again later.")
		}
		client := connectCascade(t, t.Context(), models)

		// Without a request for a response, only the commit fails.
		client.send(appendAudio(speech(1)), commitAudio())
		if event := client.next(); event.Error == nil || event.Error.Code != "provider_rate_limit" || event.ResponseID != "" || event.Usage != nil {
			t.Fatalf("event = %+v", event)
		}
		client.refused(createResponse(), "missing_turn_input")

		// A response that relied on the transcript fails with it.
		client.send(appendAudio(speech(1)), commitAudio(), appendAudio(speech(2)), commitAudio(), createResponse())
		if event := client.next(); event.Error == nil || event.ResponseID != "" {
			t.Fatalf("event = %+v", event)
		}
		if event := client.next(); event.Error == nil || event.Error.Code != "provider_rate_limit" || event.ResponseID != "resp_000001" {
			t.Fatalf("event = %+v", event)
		}
		if event := client.next(); event.Transcript != "utterance 2" {
			t.Fatalf("event = %+v", event)
		}

		// What was understood is still there to be answered.
		client.send(createResponse())
		client.until(modality.AudioServerEventResponseCompleted)
	})
}

func TestCascadeSilenceIsNoInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		models := workingModels()
		models.transcribe = func(context.Context, *modality.STTRequest) (*modality.TranscriptResponse, error) {
			time.Sleep(time.Second) // The request for a response comes first.
			return &modality.TranscriptResponse{Text: " \n"}, nil
		}
		client := connectCascade(t, t.Context(), models)
		client.send(appendAudio(speech(1)), commitAudio(), createResponse())
		if event := client.next(); event.Type != modality.AudioServerEventInputAudioCommitted || event.Transcript != "" || event.Usage.InputAudioSeconds != 1 {
			t.Fatalf("event = %+v", event)
		}
		if event := client.next(); event.Error == nil || event.Error.Code != "missing_turn_input" || event.ResponseID == "" || event.Usage == nil || *event.Usage != unused {
			t.Fatalf("event = %+v, usage = %+v", event, event.Usage)
		}
		client.refused(createResponse(), "missing_turn_input")
	})
}

// Providers bill the steps that succeeded, and the client may ask again.
func TestCascadeFailureReportsUsageAndKeepsInput(t *testing.T) {
	failure := apierror.NewError(502, "provider_error", "provider_server_error", "", "It broke.")
	exchange := func(ctx context.Context, status int) error {
		attempt, err := execution.Begin(ctx, "fake")
		if err != nil {
			return err
		}
		defer attempt.Finish()
		attempt.Responded(status)
		return failure
	}
	chatUsage := modality.AudioUsage{InputTextTokens: 20, CachedTextTokens: 4, OutputTextTokens: 5, TotalTokens: 25, Source: modality.TokenCountSourceProviderReported}
	for _, test := range []struct {
		name      string
		sabotage  func(*cascadeModels)
		wantCode  string
		wantUsage *modality.AudioUsage
	}{
		{"chat is not reached", func(models *cascadeModels) {
			models.chat = func(context.Context, *modality.ChatRequest) (*modality.ChatResponse, error) { return nil, failure }
		}, "provider_server_error", &unused},
		{"chat refuses", func(models *cascadeModels) {
			models.chat = func(ctx context.Context, _ *modality.ChatRequest) (*modality.ChatResponse, error) {
				return nil, exchange(ctx, 500)
			}
		}, "provider_server_error", &unused},
		{"answer of the chat is lost", func(models *cascadeModels) {
			models.chat = func(ctx context.Context, _ *modality.ChatRequest) (*modality.ChatResponse, error) {
				return nil, exchange(ctx, 504)
			}
		}, "provider_server_error", nil},
		{"chat returns nothing", func(models *cascadeModels) {
			models.chat = func(context.Context, *modality.ChatRequest) (*modality.ChatResponse, error) { return nil, nil }
		}, "provider_invalid_response", nil},
		{"chat answers without text", func(models *cascadeModels) {
			models.chat = func(ctx context.Context, request *modality.ChatRequest) (*modality.ChatResponse, error) {
				response, err := workingModels().chat(ctx, request)
				response.Choices = nil
				return response, err
			}
		}, "provider_invalid_response", &chatUsage},
		{"synthesis fails", func(models *cascadeModels) {
			models.synthesize = func(context.Context, *modality.TTSRequest) (*modality.AudioResponse, error) { return nil, failure }
		}, "provider_server_error", &chatUsage},
		{"synthesis returns nothing", func(models *cascadeModels) {
			models.synthesize = func(context.Context, *modality.TTSRequest) (*modality.AudioResponse, error) {
				return &modality.AudioResponse{}, nil
			}
		}, "provider_invalid_response", &chatUsage},
		{"error without a public form", func(models *cascadeModels) {
			models.synthesize = func(context.Context, *modality.TTSRequest) (*modality.AudioResponse, error) {
				return nil, errors.New("open /srv/keys: permission denied")
			}
		}, "internal_error", &chatUsage},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var question atomic.Pointer[modality.ChatRequest]
				broken := workingModels()
				test.sabotage(&broken)
				repaired := workingModels()
				repaired.chat = recordingChat(&question)
				models := &switchedModels{current: broken}
				client := connectCascade(t, execution.WithModel(t.Context(), "fake/chat"), models.models())

				client.send(inputText("hello"), createResponse())
				failed := client.until(modality.AudioServerEventError)
				last := failed[len(failed)-1]
				if last.ResponseID != "resp_000001" || last.Error.Code != test.wantCode || strings.Contains(last.Error.Message, "/srv") {
					t.Fatalf("event = %+v, error = %+v", last, last.Error)
				}
				if (last.Usage == nil) != (test.wantUsage == nil) || last.Usage != nil && *last.Usage != *test.wantUsage {
					t.Fatalf("usage = %+v, want %+v", last.Usage, test.wantUsage)
				}
				client.quiet()

				models.replace(repaired)
				client.send(createResponse())
				client.until(modality.AudioServerEventResponseCompleted)
				if got := conversation(question.Load()); !slices.Equal(got, []string{"user: hello"}) {
					t.Fatalf("messages = %q", got)
				}
			})
		})
	}
}

// The cancelled provider call returns only after the next response has ended,
// and with a result as if nothing had happened.
func TestCascadeCancelInEveryPhase(t *testing.T) {
	chatUsage := modality.AudioUsage{InputTextTokens: 20, CachedTextTokens: 4, OutputTextTokens: 5, TotalTokens: 25, Source: modality.TokenCountSourceProviderReported}
	for _, test := range []struct {
		phase     string
		block     func(models *cascadeModels, block func())
		wantUsage *modality.AudioUsage
		wantNext  []string
	}{
		{"transcription", func(models *cascadeModels, block func()) {
			next := models.transcribe
			models.transcribe = func(ctx context.Context, request *modality.STTRequest) (*modality.TranscriptResponse, error) {
				block()
				return next(ctx, request)
			}
		}, &unused, nil},
		{"chat", func(models *cascadeModels, block func()) {
			next := models.chat
			models.chat = func(ctx context.Context, request *modality.ChatRequest) (*modality.ChatResponse, error) {
				block()
				return next(ctx, request)
			}
		}, nil, []string{"user: utterance 1", "user: next"}},
		{"synthesis", func(models *cascadeModels, block func()) {
			next := models.synthesize
			models.synthesize = func(ctx context.Context, request *modality.TTSRequest) (*modality.AudioResponse, error) {
				block()
				return next(ctx, request)
			}
		}, &chatUsage, []string{"user: utterance 1", "assistant: answer to utterance 1", "user: next"}},
	} {
		t.Run(test.phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				var blocked atomic.Bool
				var question atomic.Pointer[modality.ChatRequest]
				models := workingModels()
				models.chat = recordingChat(&question)
				test.block(&models, func() {
					if blocked.CompareAndSwap(false, true) {
						<-release
					}
				})
				client := connectCascade(t, t.Context(), models)

				client.send(appendAudio(speech(1)), commitAudio(), createResponse())
				before := client.drain()
				if countTerminal(before) != 0 {
					t.Fatalf("events = %q", eventTypes(before))
				}
				client.send(cancelResponse(""), cancelResponse(""))
				cancelled := client.drain()
				if len(cancelled) != 1 || cancelled[0].ResponseID != "resp_000001" || cancelled[0].Error == nil ||
					cancelled[0].Error.Type != "response_cancelled" || cancelled[0].Error.Code != "client_cancelled" {
					t.Fatalf("events after the cancellation = %+v", cancelled)
				}
				if got := cancelled[0].Usage; (got == nil) != (test.wantUsage == nil) || got != nil && *got != *test.wantUsage {
					t.Fatalf("usage = %+v, want %+v", got, test.wantUsage)
				}

				client.send(inputText("next"), createResponse())
				if test.phase == "transcription" {
					// The utterance still belongs to the conversation, so its
					// transcript is worth waiting for.
					client.quiet()
					close(release)
				}
				next := client.until(modality.AudioServerEventResponseCompleted)
				if got := next[len(next)-1].ResponseID; got != "resp_000002" {
					t.Fatalf("completed response = %q", got)
				}
				if test.wantNext != nil {
					if got := conversation(question.Load()); !slices.Equal(got, test.wantNext) {
						t.Fatalf("messages = %q, want %q", got, test.wantNext)
					}
					close(release)
				}
				client.quiet()
			})
		})
	}
}

func TestCascadeCancelWhileAudioIsUnread(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		models := workingModels()
		models.synthesize = func(context.Context, *modality.TTSRequest) (*modality.AudioResponse, error) {
			return &modality.AudioResponse{Data: make([]byte, 48000*3*maxUnreadEvents)}, nil
		}
		client := connectCascade(t, t.Context(), models)
		client.send(inputText("hello"), createResponse())
		synctest.Wait()
		client.send(cancelResponse("resp_000001"), inputText("next"), createResponse())
		events := client.until(modality.AudioServerEventResponseCompleted)

		end := slices.IndexFunc(events, isTerminal)
		if event := events[end]; event.ResponseID != "resp_000001" || event.Error == nil || event.Usage == nil || event.Usage.OutputAudioSeconds != 3*maxUnreadEvents {
			t.Fatalf("event = %+v", event)
		}
		if end > maxUnreadEvents+1 {
			t.Fatalf("%d events were queued ahead of the client", end)
		}
		for _, event := range events[end+1:] {
			if event.ResponseID != "resp_000002" {
				t.Fatalf("event %+v follows the end of its response", event)
			}
		}
	})
}

func TestCascadeCancelNamesItsResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := connectCascade(t, t.Context(), workingModels())
		client.send(inputText("one"), createResponse())
		client.until(modality.AudioServerEventResponseCompleted)
		client.send(inputText("two"), createResponse(), cancelResponse("resp_000001"))
		if events := client.until(modality.AudioServerEventResponseCompleted); events[0].ResponseID != "resp_000002" || countTerminal(events) != 1 {
			t.Fatalf("events = %+v", events)
		}
		client.quiet()
	})
}

func TestCascadeOverridesApplyToOneResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var question atomic.Pointer[modality.ChatRequest]
		var spoken atomic.Pointer[modality.TTSRequest]
		working := workingModels()
		models := working
		models.chat = recordingChat(&question)
		models.synthesize = func(ctx context.Context, request *modality.TTSRequest) (*modality.AudioResponse, error) {
			spoken.Store(request)
			return working.synthesize(ctx, request)
		}
		client := connectCascade(t, t.Context(), models)
		client.send(modality.AudioClientEvent{Type: modality.AudioClientEventSessionUpdate, Session: &modality.AudioSessionConfig{Voice: "nova", Instructions: "Be brief."}})
		if event := client.next(); event.Type != modality.AudioServerEventSessionUpdated {
			t.Fatalf("event = %+v", event)
		}
		override := createResponse()
		override.Response = &modality.AudioResponseConfig{Voice: "alloy", Instructions: "Be verbose."}
		for _, turn := range []struct {
			create              modality.AudioClientEvent
			voice, instructions string
		}{{override, "alloy", "Be verbose."}, {createResponse(), "nova", "Be brief."}} {
			client.send(inputText("hello"), turn.create)
			client.until(modality.AudioServerEventResponseCompleted)
			if got := conversation(question.Load())[0]; got != "system: "+turn.instructions || spoken.Load().Voice != turn.voice {
				t.Fatalf("instructions = %q, voice = %q", got, spoken.Load().Voice)
			}
		}
	})
}

func TestCascadeEnforcesTheOutputLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		models := workingModels()
		models.chat = func(ctx context.Context, request *modality.ChatRequest) (*modality.ChatResponse, error) {
			if request.MaxTokens != 64 {
				t.Errorf("max tokens = %d, want 64", request.MaxTokens)
			}
			response, err := workingModels().chat(ctx, request)
			response.Choices[0].FinishReason = "length"
			return response, err
		}
		client := connectCascade(t, t.Context(), models)
		client.send(inputText("hello"), createResponse())
		events := client.until(modality.AudioServerEventError)
		last := events[len(events)-1]
		if last.Error.Type != "response_incomplete" || last.Error.Code != "max_output_tokens" || last.Usage == nil || last.Usage.OutputAudioSeconds == 0 {
			t.Fatalf("event = %+v, error = %+v", last, last.Error)
		}
		client.refused(createResponse(), "missing_turn_input")
	})
}

func TestCascadeSpeaksRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		models := workingModels()
		models.chat = func(context.Context, *modality.ChatRequest) (*modality.ChatResponse, error) {
			return &modality.ChatResponse{Choices: []modality.ChatChoice{{Message: modality.ChatMessage{Role: "assistant", Refusal: "I cannot help with that."}, FinishReason: "stop"}}}, nil
		}
		client := connectCascade(t, t.Context(), models)
		client.send(inputText("hello"), createResponse())
		if events := client.until(modality.AudioServerEventResponseCompleted); events[1].Text != "I cannot help with that." {
			t.Fatalf("event = %+v", events[1])
		}
	})
}

func TestCascadeRefusesVoiceDetection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		detection := &modality.AudioSessionConfig{TurnDetection: &modality.TurnDetectionConfig{Mode: modality.TurnDetectionServerVAD}}
		adapter := NewCascadeAdapter(workingModels().options())
		if err := adapter.ValidateConfig(detection); errorCode(err) != "unsupported_turn_detection" {
			t.Fatalf("ValidateConfig() = %v", err)
		}
		if session, err := adapter.Connect(t.Context(), detection); session != nil || errorCode(err) != "unsupported_turn_detection" {
			t.Fatalf("Connect() = %v, %v", session, err)
		}
		client := connectCascade(t, t.Context(), workingModels())
		client.refused(modality.AudioClientEvent{Type: modality.AudioClientEventSessionUpdate, Session: detection}, "unsupported_turn_detection")
		client.quiet()
	})
}

func TestCascadeSurvivesPanickingAdapters(t *testing.T) {
	for name, sabotage := range map[string]func(*cascadeModels){
		"transcription": func(models *cascadeModels) {
			models.transcribe = func(context.Context, *modality.STTRequest) (*modality.TranscriptResponse, error) {
				time.Sleep(time.Second) // The request for a response comes first.
				panic("bug")
			}
		},
		"chat": func(models *cascadeModels) {
			models.chat = func(context.Context, *modality.ChatRequest) (*modality.ChatResponse, error) { panic("bug") }
		},
		"synthesis": func(models *cascadeModels) {
			models.synthesize = func(context.Context, *modality.TTSRequest) (*modality.AudioResponse, error) { panic("bug") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				broken := workingModels()
				sabotage(&broken)
				models := &switchedModels{current: broken}
				client := connectCascade(t, t.Context(), models.models())
				client.send(appendAudio(speech(1)), commitAudio(), createResponse())
				time.Sleep(time.Second)
				events := client.drain()
				if last := events[len(events)-1]; last.Error == nil || last.Error.Code != "provider_invalid_response" || last.ResponseID == "" {
					t.Fatalf("event = %+v", last)
				}
				models.replace(workingModels())
				client.send(inputText("still there?"), createResponse())
				client.until(modality.AudioServerEventResponseCompleted)
			})
		})
	}
}

func TestCascadeIgnoresAnAbsentReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		models := workingModels()
		models.synthesize = func(context.Context, *modality.TTSRequest) (*modality.AudioResponse, error) {
			return &modality.AudioResponse{Data: make([]byte, 48000*3*maxUnreadEvents)}, nil
		}
		client := connectCascade(t, t.Context(), models)
		started := time.Now()
		for range 10 * maxUnreadEvents {
			client.send(modality.AudioClientEvent{Type: modality.AudioClientEventSessionUpdate, Session: &modality.AudioSessionConfig{Voice: "nova"}})
		}
		client.send(appendAudio(speech(1)), commitAudio(), createResponse())
		synctest.Wait()
		client.send(cancelResponse(""), inputText("next"), createResponse())
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(started); waited != 0 {
			t.Fatalf("an absent reader held the session up for %v", waited)
		}
	})
}

func TestCascadeCloseStopsProviderCalls(t *testing.T) {
	blockUntilCancelled := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	for name, sabotage := range map[string]func(*cascadeModels){
		"transcription": func(models *cascadeModels) {
			models.transcribe = func(ctx context.Context, _ *modality.STTRequest) (*modality.TranscriptResponse, error) {
				return nil, blockUntilCancelled(ctx)
			}
		},
		"chat": func(models *cascadeModels) {
			models.chat = func(ctx context.Context, _ *modality.ChatRequest) (*modality.ChatResponse, error) {
				return nil, blockUntilCancelled(ctx)
			}
		},
		"synthesis": func(models *cascadeModels) {
			models.synthesize = func(ctx context.Context, _ *modality.TTSRequest) (*modality.AudioResponse, error) {
				return nil, blockUntilCancelled(ctx)
			}
		},
	} {
		for _, ending := range []string{"close", "close event", "context"} {
			t.Run(name+" "+ending, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					models := workingModels()
					sabotage(&models)
					client := connectCascade(t, ctx, models)
					client.send(appendAudio(speech(1)), commitAudio(), appendAudio(speech(2)), commitAudio(), createResponse())
					client.drain()
					switch ending {
					case "close":
						_ = client.Close()
					case "close event":
						client.send(modality.AudioClientEvent{Type: modality.AudioClientEventSessionClose})
					case "context":
						cancel()
					}
					synctest.Wait()
					if event, open := <-client.Events(); open {
						t.Fatalf("event %+v after the end of the session", event)
					}
					client.refused(createResponse(), "session_closed")
					if err := client.Close(); err != nil {
						t.Fatal(err)
					}
				})
			})
		}
	}
}

func TestCascadeConcurrentUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := connectCascade(t, t.Context(), workingModels())
		var senders sync.WaitGroup
		for range 4 {
			senders.Go(func() {
				for i := range 50 {
					for _, event := range []modality.AudioClientEvent{appendAudio(speech(1)), commitAudio(), inputText("hello"), createResponse(), cancelResponse(""), createResponse()} {
						if err := client.Send(event); err != nil && errorCode(err) == "" {
							t.Errorf("Send(%s) = %v", event.Type, err)
						}
					}
					if i%10 == 0 {
						time.Sleep(time.Millisecond)
					}
				}
			})
		}
		done := make(chan struct{})
		go func() {
			senders.Wait()
			close(done)
		}()
		open := map[string]bool{}
		for running := true; running; {
			select {
			case event := <-client.Events():
				switch {
				case event.Type == modality.AudioServerEventResponseCreated:
					open[event.ResponseID] = true
				case isTerminal(event) && event.ResponseID != "":
					open[event.ResponseID] = false
				case event.ResponseID != "" && !open[event.ResponseID]:
					t.Errorf("event %+v outside its response", event)
				}
			case <-done:
				running = false
			}
		}
		for _, event := range client.drain() {
			if isTerminal(event) {
				open[event.ResponseID] = false
			}
		}
		for id, running := range open {
			if running {
				t.Errorf("response %s never ended", id)
			}
		}
	})
}

func TestCascadeAdapterWithMissingParts(t *testing.T) {
	complete := workingModels().options()
	if err := NewCascadeAdapter(complete).ValidateConfig(nil); err != nil {
		t.Fatal(err)
	}
	withoutRate, withoutChat, withoutTranscriber, withoutSynthesizer := complete, complete, complete, complete
	withoutRate.SynthesisRateHz = 0
	withoutChat.Chat = nil
	withoutTranscriber.Transcribe = nil
	withoutSynthesizer.Synthesize = nil
	for _, options := range []CascadeOptions{withoutRate, withoutChat, withoutTranscriber, withoutSynthesizer} {
		adapter := NewCascadeAdapter(options)
		if session, err := adapter.Connect(t.Context(), nil); session != nil || errorCode(err) != "adapter_unavailable" {
			t.Fatalf("Connect() = %v, %v", session, err)
		}
	}
	var missing *CascadeAdapter
	if err := missing.ValidateConfig(nil); errorCode(err) != "adapter_unavailable" {
		t.Fatalf("ValidateConfig() = %v", err)
	}
}

func TestPipelineModels(t *testing.T) {
	models, complete := PipelineModels("openai", config.AudioPipelineConfig{ChatModel: " gpt-6-luna ", STTModel: "openai/whisper-1", TTSModel: "speech-model"})
	if want := (config.AudioPipelineConfig{ChatModel: "openai/gpt-6-luna", STTModel: "openai/whisper-1", TTSModel: "openai/speech-model"}); !complete || models != want {
		t.Fatalf("PipelineModels() = %+v, %t", models, complete)
	}
	for _, pipeline := range []config.AudioPipelineConfig{{}, {ChatModel: "a", STTModel: "b"}, {ChatModel: "a", TTSModel: "c"}, {ChatModel: " ", STTModel: "b", TTSModel: "c"}} {
		if _, complete := PipelineModels("openai", pipeline); complete {
			t.Fatalf("PipelineModels(%+v) is complete", pipeline)
		}
	}
}

// cascadeModels stands in for the three providers of a cascade.
type cascadeModels struct {
	transcribe Transcriber
	chat       func(context.Context, *modality.ChatRequest) (*modality.ChatResponse, error)
	synthesize Synthesizer
}

func workingModels() cascadeModels {
	return cascadeModels{
		// The transcript names the value of the first sample; see speech.
		transcribe: func(_ context.Context, request *modality.STTRequest) (*modality.TranscriptResponse, error) {
			return &modality.TranscriptResponse{Text: fmt.Sprintf("utterance %d", binary.LittleEndian.Uint16(request.File[wavHeaderBytes:]))}, nil
		},
		chat: func(_ context.Context, request *modality.ChatRequest) (*modality.ChatResponse, error) {
			question := *request.Messages[len(request.Messages)-1].Content.Text
			return &modality.ChatResponse{
				Choices: []modality.ChatChoice{{Message: textMessage("assistant", "answer to "+question), FinishReason: "stop"}},
				Usage:   modality.Usage{PromptTokens: 20, CachedInputTokens: 4, CompletionTokens: 5, TotalTokens: 25, Source: modality.TokenCountSourceProviderReported},
			}, nil
		},
		synthesize: func(context.Context, *modality.TTSRequest) (*modality.AudioResponse, error) {
			return &modality.AudioResponse{Data: make([]byte, 4800)}, nil
		},
	}
}

func (m cascadeModels) options() CascadeOptions {
	return CascadeOptions{
		Model:           "provider/audio",
		Pipeline:        config.AudioPipelineConfig{ChatModel: "provider/chat", STTModel: "provider/stt", TTSModel: "provider/tts"},
		Chat:            chatFunc(m.chat),
		Transcribe:      m.transcribe,
		Synthesize:      m.synthesize,
		SynthesisRateHz: 24000,
	}
}

type chatFunc func(context.Context, *modality.ChatRequest) (*modality.ChatResponse, error)

func (f chatFunc) Complete(ctx context.Context, request *modality.ChatRequest) (*modality.ChatResponse, error) {
	return f(ctx, request)
}

func (chatFunc) Stream(context.Context, *modality.ChatRequest) (<-chan modality.ChatChunk, error) {
	return nil, errors.New("a cascade does not stream its chat")
}

// switchedModels lets a test repair its providers during a session.
type switchedModels struct {
	mu      sync.Mutex
	current cascadeModels
}

func (s *switchedModels) get() cascadeModels {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *switchedModels) replace(models cascadeModels) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = models
}

func (s *switchedModels) models() cascadeModels {
	return cascadeModels{
		transcribe: func(ctx context.Context, request *modality.STTRequest) (*modality.TranscriptResponse, error) {
			return s.get().transcribe(ctx, request)
		},
		chat: func(ctx context.Context, request *modality.ChatRequest) (*modality.ChatResponse, error) {
			return s.get().chat(ctx, request)
		},
		synthesize: func(ctx context.Context, request *modality.TTSRequest) (*modality.AudioResponse, error) {
			return s.get().synthesize(ctx, request)
		},
	}
}

func recordingChat(last *atomic.Pointer[modality.ChatRequest]) func(context.Context, *modality.ChatRequest) (*modality.ChatResponse, error) {
	return func(ctx context.Context, request *modality.ChatRequest) (*modality.ChatResponse, error) {
		last.Store(request)
		return workingModels().chat(ctx, request)
	}
}

func conversation(request *modality.ChatRequest) []string {
	var lines []string
	for _, message := range request.Messages {
		lines = append(lines, message.Role+": "+*message.Content.Text)
	}
	return lines
}

// cascadeClient is the client side of a session.
type cascadeClient struct {
	modality.AudioSession
	t *testing.T
}

func connectCascade(t *testing.T, ctx context.Context, models cascadeModels) *cascadeClient {
	t.Helper()
	session, err := NewCascadeAdapter(models.options()).Connect(ctx, &modality.AudioSessionConfig{MaxOutputTokens: 64})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return &cascadeClient{AudioSession: session, t: t}
}

func (c *cascadeClient) send(events ...modality.AudioClientEvent) {
	c.t.Helper()
	for _, event := range events {
		if err := c.Send(event); err != nil {
			c.t.Fatalf("Send(%s) = %v", event.Type, err)
		}
	}
}

func (c *cascadeClient) refused(event modality.AudioClientEvent, wantCode string) {
	c.t.Helper()
	if err := c.Send(event); errorCode(err) != wantCode {
		c.t.Fatalf("Send(%s) = %v, want code %s", event.Type, err, wantCode)
	}
}

func (c *cascadeClient) next() modality.AudioServerEvent {
	c.t.Helper()
	select {
	case event, open := <-c.Events():
		if !open {
			c.t.Fatal("the session ended")
		}
		return event
	case <-time.After(5 * time.Second):
		c.t.Fatal("no event arrived")
	}
	return modality.AudioServerEvent{}
}

// until reads up to and including the next event of the given type.
func (c *cascadeClient) until(eventType string) []modality.AudioServerEvent {
	c.t.Helper()
	var events []modality.AudioServerEvent
	for {
		event := c.next()
		events = append(events, event)
		if event.Type == eventType {
			return events
		}
		if event.Error != nil && eventType == modality.AudioServerEventResponseCompleted && event.Error.Type != "response_cancelled" {
			c.t.Fatalf("unexpected error: %+v", event.Error)
		}
	}
}

// drain reads events until the session has nothing left to do. It works inside
// synctest only.
func (c *cascadeClient) drain() []modality.AudioServerEvent {
	var events []modality.AudioServerEvent
	for {
		synctest.Wait()
		select {
		case event, open := <-c.Events():
			if !open {
				return events
			}
			events = append(events, event)
		default:
			return events
		}
	}
}

func (c *cascadeClient) quiet() {
	c.t.Helper()
	if events := c.drain(); len(events) != 0 {
		c.t.Fatalf("unexpected events: %+v", events)
	}
}

func inputText(text string) modality.AudioClientEvent {
	return modality.AudioClientEvent{Type: modality.AudioClientEventInputText, Text: text}
}

func appendAudio(pcm []byte) modality.AudioClientEvent {
	return modality.AudioClientEvent{Type: modality.AudioClientEventInputAudioAppend, Audio: base64.StdEncoding.EncodeToString(pcm)}
}

func commitAudio() modality.AudioClientEvent {
	return modality.AudioClientEvent{Type: modality.AudioClientEventInputAudioCommit}
}

func createResponse() modality.AudioClientEvent {
	return modality.AudioClientEvent{Type: modality.AudioClientEventResponseCreate}
}

func cancelResponse(responseID string) modality.AudioClientEvent {
	return modality.AudioClientEvent{Type: modality.AudioClientEventResponseCancel, ResponseID: responseID}
}

// speech is one second of audio that the fake transcriber understands as
// "utterance n".
func speech(n int16) []byte {
	return encodePCM(slices.Repeat([]int16{n}, ClientSampleRateHz)...)
}

func decodeAudio(t *testing.T, encoded string) []byte {
	t.Helper()
	pcm, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return pcm
}

func eventTypes(events []modality.AudioServerEvent) []string {
	var types []string
	for _, event := range events {
		types = append(types, event.Type)
	}
	return types
}

func isTerminal(event modality.AudioServerEvent) bool {
	return event.Type == modality.AudioServerEventResponseCompleted || event.Type == modality.AudioServerEventError && event.ResponseID != ""
}

func countTerminal(events []modality.AudioServerEvent) int {
	count := 0
	for _, event := range events {
		if isTerminal(event) {
			count++
		}
	}
	return count
}
