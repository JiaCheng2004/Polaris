package realtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	durablebudget "github.com/JiaCheng2004/Polaris/internal/durable/budget"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gorilla/websocket"
)

type (
	command = modality.AudioClientEvent
	event   = modality.AudioServerEvent
)

var (
	speech  = command{Type: modality.AudioClientEventInputAudioAppend, Audio: "AAAA"}
	request = command{Type: modality.AudioClientEventResponseCreate}
	cancel  = command{Type: modality.AudioClientEventResponseCancel}
	goodbye = command{Type: modality.AudioClientEventSessionClose}
)

func created(id string) event {
	return event{Type: modality.AudioServerEventResponseCreated, ResponseID: id}
}

func completed(id string, tokens int) event {
	return event{Type: modality.AudioServerEventResponseCompleted, ResponseID: id, Usage: used(tokens)}
}

func failed(id, kind string, usage *modality.AudioUsage) event {
	return event{Type: modality.AudioServerEventError, ResponseID: id, Usage: usage, Error: &modality.AudioError{Type: kind, Code: "code", Message: "Message."}}
}

// answers makes the provider answer the requests for a response, one after the
// other, with the given events.
func (g *gateway) answers(responses ...[]event) {
	g.audio.respond = func(got command) error {
		if got.Type == request.Type && len(responses) > 0 {
			g.audio.say(responses[0]...)
			responses = responses[1:]
		}
		return nil
	}
}

func (g *gateway) assertState(want string) {
	g.t.Helper()
	if got := g.sessions.state(); got != want {
		g.t.Errorf("session = %s, want %s", got, want)
	}
}

// expect reads events until one has the type of want, which it returns.
func (c *client[In, Out]) expect(kinds ...string) (last Out) {
	c.t.Helper()
	for _, kind := range kinds {
		last = c.next()
		if got := fmt.Sprintf("%+v", last); !strings.HasPrefix(got, "{Type:"+kind+" ") {
			c.t.Fatalf("event = %s, want %s", got, kind)
		}
	}
	return last
}

func wantRefusal(t *testing.T, got event, id int, kind, code string) {
	t.Helper()
	if got.Type != "error" || got.Error == nil || got.Error.Type != kind || got.Error.Code != code || got.Error.Message == "" ||
		got.EventID != fmt.Sprintf("evt_gateway_%06d", id) {
		t.Fatalf("event = %+v, want error %d: %s %s", got, id, kind, code)
	}
}

func TestConversation(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		usage := modality.AudioUsage{InputAudioTokens: 20, OutputAudioTokens: 7, OutputTextTokens: 3, TotalTokens: 30, Source: modality.TokenCountSourceProviderReported}
		g.answers([]event{
			created("a"),
			{Type: modality.AudioServerEventResponseAudioDelta, ResponseID: "a", Audio: "AAAA"},
			{Type: modality.AudioServerEventResponseCompleted, ResponseID: "a", Usage: &usage},
		})

		client := g.talk()
		first := client.next()
		if first.Type != "session.created" || first.EventID != "evt_000000" || first.Session == nil || first.Session.Model != audioModel || first.Session.ClientSecret != "" {
			t.Fatalf("first event = %+v", first)
		}
		client.send(speech, request)
		for number, want := range []string{"response.created", "response.audio.delta", "response.completed"} {
			if got := client.next(); got.Type != want || got.ResponseID != "a" || got.EventID != fmt.Sprintf("evt_%06d", number+1) {
				t.Fatalf("event = %+v, want %s", got, want)
			}
		}
		client.send(goodbye)
		client.ended(1000, "")

		outcome := g.finished()
		if outcome.StatusCode != 101 || outcome.ErrorType != "" || outcome.Model != audioModel || outcome.Provider != "openai" || outcome.Modality != modality.ModalityAudio ||
			outcome.InputAudioTokens != 20 || outcome.TotalTokens != 30 || outcome.TokenSource != modality.TokenCountSourceProviderReported {
			t.Errorf("outcome = %+v", outcome)
		}
		if g.caller.ProjectID != "project" || g.caller.KeyID != "key" || g.caller.Mode != "project" || g.caller.TokenSource != "session_secret" {
			t.Errorf("caller = %+v", g.caller)
		}
		g.assertMetric(`polaris_active_streams{modality="audio",operation="realtime",provider="openai"} 0`)
		g.assertState("completed, 30")
		if g.budget.held[0] != oneAnswer || g.budget.dispatched != 1 || g.budget.released != 0 || len(g.budget.charges()) != 0 || len(g.errors) != 0 {
			t.Errorf("budget = %+v, errors = %v", g.budget, g.errors)
		}
		if got := g.audio.got(); len(got) != 2 || got[0] != speech || got[1] != request {
			t.Errorf("the provider got %+v", got)
		}
		if g.audio.sessions != 0 {
			t.Error("the session with the provider was not closed")
		}
		// The circuit breaker has to know the model that a connection serves.
		ctx, gate := executiontest.Record(context.WithoutCancel(g.audio.ctx))
		attempt, err := execution.Begin(ctx, "openai")
		if err != nil {
			t.Fatal(err)
		}
		attempt.Finish()
		if events := gate.Events(); events[0] != "admit openai "+audioModel {
			t.Errorf("events = %q", events)
		}
	})
}

func TestTranscription(t *testing.T) {
	bubble(t, func(t *testing.T) {
		type (
			command = modality.StreamingTranscriptionClientEvent
			event   = modality.StreamingTranscriptionServerEvent
		)
		g := newGateway(t, nil)
		client := join[command, event](g, g.mustCreate(transcriptionPath, `{"model":"bytedance/transcription-test","language":"en"}`))
		if first := client.next(); first.Type != "session.created" || first.Session == nil || first.Session.Object != "audio.transcription.session" {
			t.Fatalf("first event = %+v", first)
		}
		client.send(command{Type: "input_audio.append", Audio: "AAAA"}, command{Type: "input_audio.append", Audio: "%", EventID: "x"})
		g.transcription.say(event{Type: "transcript.delta", Text: "hel"}, event{Type: "transcript.completed", Transcript: &modality.TranscriptResponse{Text: "hello"}})
		client.expect("transcript.delta", "transcript.completed")
		client.send(command{Type: "session.close"})
		client.ended(1000, "")
		if outcome := g.finished(); outcome.StatusCode != 101 || outcome.Modality != modality.ModalityVoice {
			t.Errorf("outcome = %+v", outcome)
		}
		g.assertState("completed, 600")

		client = join[command, event](g, g.mustCreate(transcriptionPath, transcriptionBody))
		client.send(command{Type: "session.close"})
		g.finished()
		g.assertState("completed, 0")
	})
}

// The reservation of a session is enough for one answer. The ones before are paid
// when the client asks for the next.
func TestAnswersArePaidOneByOne(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.answers([]event{created("a"), completed("a", 10)}, []event{created("b"), completed("b", 20)}, []event{created("c"), completed("c", 30)}, nil)
		client := g.talk()
		client.next()
		for range 3 {
			client.send(request)
			client.expect("response.created", "response.completed")
		}
		if got := g.budget.charges(); !slices.Equal(got, []int64{10, 20}) {
			t.Errorf("charges = %d", got)
		}
		client.send(goodbye)
		g.finished()
		g.assertState("completed, 30")
	})
}

// A payment is not interrupted, or nobody would know whether the money is gone.
func TestPaymentsOutliveTheSession(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.answers([]event{completed("a", 10)}, []event{completed("b", 20)})
		client := g.talk()
		client.send(request)
		client.expect("session.created", "response.completed")
		g.budget.delay = 3 * time.Second
		client.send(request)
		synctest.Wait()
		g.drainer.Drain(t.Context())
		g.finished()
		if got := g.budget.charges(); !slices.Equal(got, []int64{10}) {
			t.Errorf("charges = %d", got)
		}
		if got := g.audio.got(); len(got) != 1 {
			t.Errorf("an answer was requested although the session is over: %+v", got)
		}
		g.assertState("completed, 0")
	})
}

func TestUnlimitedBudgetDisappears(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.budget.broke = durablebudget.ErrNoActivePolicy // archived while the session goes on
		g.answers([]event{completed("a", 10)}, []event{completed("b", 20)})
		client := g.talk()
		client.next()
		for range 2 {
			client.send(request)
			client.expect("response.completed")
		}
	})
}

func TestNoAnswerWithoutMoney(t *testing.T) {
	for name, test := range map[string]struct {
		breaks     func(*fakeBudget)
		kind, code string
	}{
		"exhausted":   {func(b *fakeBudget) { b.limit = 9 }, "budget_exceeded", "budget_exceeded"},
		"unreachable": {func(b *fakeBudget) { b.broke = errors.New("down") }, "internal_error", "budget_authority_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, nil)
				test.breaks(g.budget)
				g.answers([]event{completed("a", 10)}, []event{completed("b", 20)})
				client := g.talk()
				client.send(request)
				client.expect("session.created", "response.completed")
				client.send(request)
				wantRefusal(t, client.next(), 1, test.kind, test.code)
				if name == "exhausted" {
					g.assertMetric(`polaris_budget_denials_total{operation="realtime"} 1`)
				}
				if got := g.audio.got(); len(got) != 1 {
					t.Errorf("the provider got %+v", got)
				}

				g.budget.mu.Lock()
				g.budget.limit, g.budget.broke = 100, nil
				g.budget.mu.Unlock()
				client.send(request)
				client.expect("response.completed")
				client.send(goodbye)
				g.finished()
				g.assertState("completed, 20")
			})
		})
	}
}

// The connection to the database can break when a charge is booked already. It must not be
// booked again, neither with the next answer nor at the end of the session. The answers after
// that have charges of their own.
func TestLostChargeIsPaidOnce(t *testing.T) {
	for name, test := range map[string]struct {
		requests int
		charges  []int64
		state    string
	}{
		"next answer":      {1, []int64{10}, "completed, 20"},
		"two more answers": {2, []int64{10, 20}, "completed, 30"},
		"end of session":   {0, []int64{10}, "completed, 0"},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, nil)
				g.budget.silent = true
				g.answers([]event{completed("a", 10)}, []event{completed("b", 20)}, []event{completed("c", 30)})
				client := g.talk()
				client.send(request)
				client.expect("session.created", "response.completed")
				client.send(request)
				wantRefusal(t, client.next(), 1, "internal_error", "budget_authority_unavailable")
				g.budget.mu.Lock()
				g.budget.silent = false
				g.budget.mu.Unlock()
				for range test.requests {
					client.send(request)
					client.expect("response.completed")
				}
				client.send(goodbye)
				g.finished()
				if got := g.budget.charges(); !slices.Equal(got, test.charges) {
					t.Errorf("charges = %d", got)
				}
				g.assertState(test.state)
			})
		})
	}
}

func TestOneAnswerAtATime(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.answers([]event{created("a")}, []event{created("b"), completed("b", 5)})
		client := g.talk()
		client.send(request)
		client.expect("session.created", "response.created")
		client.send(request)
		wantRefusal(t, client.next(), 1, "conflict_error", "response_in_progress")

		// The provider needs some time to stop. The next request waits for it, because
		// nobody knows yet what the first answer costs.
		client.send(cancel)
		go func() {
			time.Sleep(time.Second)
			g.audio.say(failed("a", "response_cancelled", used(3)))
		}()
		client.send(request)
		if got := g.audio.got(); len(got) != 2 {
			t.Fatalf("the provider got %+v", got)
		}
		client.expect("error", "response.created", "response.completed")
		if got := g.budget.charges(); !slices.Equal(got, []int64{3}) {
			t.Errorf("charges = %d", got)
		}

		client.send(goodbye)
		if outcome := g.finished(); outcome.StatusCode != 101 {
			t.Errorf("a cancelled answer counts as a failure: %+v", outcome)
		}
		g.assertState("completed, 5")
	})
}

// Only a request that follows a cancellation waits, whatever comes between them.
func TestOnlyCancelledAnswersAreAwaited(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.answers([]event{created("a")}, []event{created("b")})
		client := g.talk()
		client.send(request)
		client.expect("session.created", "response.created")
		client.send(cancel, speech, request)
		synctest.Wait()
		g.audio.say(failed("a", "response_cancelled", used(3)))
		client.expect("error", "response.created")

		start := time.Now()
		client.send(speech, request)
		wantRefusal(t, client.next(), 1, "conflict_error", "response_in_progress")
		if waited := time.Since(start); waited > 0 {
			t.Errorf("the request was refused after %s", waited)
		}
	})
}

// A client that does not confirm the end of a session cannot delay it.
func TestSilentGoodbye(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		client := g.talk()
		client.next()
		client.conn.SetCloseHandler(func(int, string) error { return nil })
		start := time.Now()
		client.send(goodbye)
		client.ended(1000, "")
		g.finished()
		if waited := time.Since(start); waited > closeWait {
			t.Errorf("the session ended after %s", waited)
		}
	})
}

func TestCancelledAnswerNeverEnds(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.answers([]event{created("a")})
		client := g.talk()
		client.send(request, cancel, request)
		client.expect("session.created", "response.created")
		wantRefusal(t, client.next(), 1, "conflict_error", "response_in_progress")
		client.send(goodbye)
		g.finished()
		g.assertState(fmt.Sprintf("completed, %d", oneAnswer))
	})
}

// An event that the provider did not get costs nothing, and the session goes on.
func TestEventsThatDoNotReachTheProvider(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.audio.respond = func(got command) error {
			switch got.Type {
			case request.Type:
				return apierror.InvalidRequest("missing_turn_input", "", "No input.")
			case speech.Type:
				return errors.New("something with a password")
			}
			return nil
		}
		client := g.talk()
		client.next()
		client.send(request)
		wantRefusal(t, client.next(), 1, "invalid_request_error", "missing_turn_input")
		client.send(speech)
		wantRefusal(t, client.next(), 2, "internal_error", "internal_error")
		client.send(command{Type: "session.update", Session: &modality.AudioSessionConfig{TurnDetection: &modality.TurnDetectionConfig{Mode: "server_vad"}}})
		if got := client.next(); got.Error.Param != "session.turn_detection.mode" {
			t.Errorf("event = %+v", got)
		}
		for number, test := range []struct{ message, code, param, id string }{
			{"{", "invalid_json", "", ""},
			{"[]", "invalid_json", "", ""},
			{`{"type":1}`, "invalid_json", "type", ""},
			{`{"event_id":"mine","type":"input_text","text":"a","volume":3}`, "invalid_json", "volume", "mine"},
			{`{"event_id":"mine","type":"input_text"}`, "missing_text", "text", "mine"},
			{`{"event_id":"mine","type":"response.create","text":"Hello."}`, "invalid_json", "text", "mine"},
			{`{"type":"session.close","audio":"AAAA"}`, "invalid_json", "audio", ""},
			{`{"type":"session.update"}`, "missing_session", "session", ""},
			{`{"type":"session.update","session":{"routing":{"cost_tier":"low"}}}`, "invalid_json", "session.routing", ""},
			{`{"type":"response.rewind"}`, "unknown_event_type", "type", ""},
			{`{}`, "unknown_event_type", "type", ""},
		} {
			client.sendRaw(test.message)
			got := client.next()
			wantRefusal(t, got, 4+number, "invalid_request_error", test.code)
			if got.Error.Param != test.param || got.Error.EventID != test.id {
				t.Errorf("%s: %+v, want param %q of event %q", test.message, got.Error, test.param, test.id)
			}
		}
		if got := g.audio.got(); len(got) != 2 {
			t.Errorf("the provider got %+v", got)
		}
		client.send(goodbye)
		client.ended(1000, "")
		g.finished()
		g.assertState("completed, 0")
	})
}

func TestRefusedAnswersCostNothing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		refused := failed("", "invalid_request_error", nil)
		refused.ResponseRefused = true
		g.answers([]event{refused}, []event{completed("a", 4)})
		client := g.talk()
		client.send(request)
		client.expect("session.created", "error")
		client.send(request)
		client.expect("response.completed")
		client.send(goodbye)
		if outcome := g.finished(); outcome.StatusCode != 101 {
			t.Errorf("outcome = %+v", outcome)
		}
		g.assertState("completed, 4")
	})
}

// What the provider refuses beside an answer does not make the answer any cheaper.
func TestRefusedEventsDoNotEndAnswers(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.audio.respond = func(got command) error {
			if got.Type == speech.Type {
				return apierror.InvalidRequest("invalid_audio", "audio", "No.")
			}
			return nil
		}
		client := g.talk()
		client.next()
		client.send(request, speech)
		wantRefusal(t, client.next(), 1, "invalid_request_error", "invalid_audio")
		client.send(goodbye)
		g.finished()
		g.assertState(fmt.Sprintf("completed, %d", oneAnswer))
	})
}

// interruptions are the ways in which a session can end before its answer does.
var interruptions = map[string]struct {
	end    func(g *gateway, c *client[command, event])
	status int
	kind   string
}{
	"client says goodbye": {func(_ *gateway, c *client[command, event]) { c.send(goodbye) }, 101, ""},
	"client closes": {func(_ *gateway, c *client[command, event]) {
		_ = c.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1000, ""), time.Now().Add(time.Second))
	}, 101, ""},
	"client closes without a reason": {func(_ *gateway, c *client[command, event]) {
		_ = c.conn.WriteControl(websocket.CloseMessage, nil, time.Now().Add(time.Second))
	}, 101, ""},
	"client vanishes": {func(_ *gateway, c *client[command, event]) { _ = c.conn.NetConn().Close() }, 499, "client_disconnected"},
	"client hangs": {func(_ *gateway, c *client[command, event]) {
		c.mute.Store(true)
		time.Sleep(time.Minute)
	}, 499, "client_disconnected"},
	"time is up":      {func(*gateway, *client[command, event]) { time.Sleep(5 * time.Minute) }, 101, ""},
	"server restarts": {func(g *gateway, _ *client[command, event]) { g.drainer.Drain(context.Background()) }, 101, ""},
}

// The gateway cancels the answer and waits until the provider says what it cost,
// even if the request ends together with the session.
func TestInterruptedAnswersCostWhatTheyUsed(t *testing.T) {
	for name, test := range interruptions {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, func(cfg *config.Config) { cfg.Reliability.AttemptBudget.RequestDeadline = 5 * time.Minute })
				g.audio.respond = func(got command) error {
					switch got.Type {
					case request.Type:
						g.audio.say(created("a"))
					case cancel.Type:
						g.audio.say(event{Type: "response.text.delta", ResponseID: "a", Text: "late"}, failed("a", "response_cancelled", used(7)))
					}
					return nil
				}
				client := g.talk()
				client.send(request)
				client.expect("session.created", "response.created")
				test.end(g, client)
				outcome := g.finished()
				g.assertState("completed, 7")
				if outcome.StatusCode != test.status || outcome.ErrorType != test.kind || outcome.PromptTokens != 7 {
					t.Errorf("outcome = %+v", outcome)
				}
				if got := g.audio.got(); len(got) != 2 || got[1] != cancel {
					t.Errorf("the provider got %+v", got)
				}
			})
		})
	}
}

func TestInterruptedAnswersOfASilentProvider(t *testing.T) {
	for name, test := range map[string]struct {
		silence func(g *gateway) error
		wait    time.Duration
	}{
		"no reaction":   {func(*gateway) error { return nil }, lastAnswerWait},
		"not connected": {func(*gateway) error { return errors.New("closed") }, 0},
		"hangs up":      {func(g *gateway) error { close(g.audio.events); return nil }, 0},
		"talks rubbish": {func(g *gateway) error { g.audio.say(event{Type: "response.text.delta"}); return nil }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, nil)
				g.audio.respond = func(got command) error {
					if got.Type == cancel.Type {
						return test.silence(g)
					}
					return nil
				}
				client := g.talk()
				client.send(request)
				synctest.Wait()
				client.send(goodbye)
				start := time.Now()
				g.finished()
				if waited := time.Since(start); waited != test.wait {
					t.Errorf("the session waited for %s, want %s", waited, test.wait)
				}
				g.assertState(fmt.Sprintf("completed, %d", oneAnswer))
			})
		})
	}
}

func TestIdleSessionsAreNotCancelled(t *testing.T) {
	for name, test := range interruptions {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, nil)
				client := g.talk()
				client.next()
				client.send(speech)
				test.end(g, client)
				g.finished()
				if got := g.audio.got(); len(got) != 1 {
					t.Errorf("the provider got %+v", got)
				}
				g.assertState("completed, 0")
			})
		})
	}
}

func TestClosingReasons(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		client := g.talk()
		client.next()
		time.Sleep(5*time.Minute - time.Second)
		if g.drainer.Sessions() != 1 {
			t.Fatal("the session ended early, although the client answers pings")
		}
		time.Sleep(time.Second)
		client.ended(1001, "session deadline reached")

		client = g.talk()
		client.next()
		drained := make(chan struct{})
		go func() {
			g.drainer.Drain(t.Context())
			close(drained)
		}()
		client.ended(1012, "server shutting down")
		<-drained
		g.assertState("completed, 0")
		g.refused(g.mustCreate(audioPath, audioBody), 503, "server_shutting_down")
		g.assertState("issued")
	})
}

func TestInputLimitEndsTheSession(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		client := g.talk()
		client.next()
		most := strings.Repeat("x", maxInputTextBytes/2)
		client.send(command{Type: "input_text", Text: most})
		client.send(command{Type: "session.update", Session: &modality.AudioSessionConfig{Instructions: most[1:]}})
		client.send(command{Type: "response.create", Response: &modality.AudioResponseConfig{Instructions: "xy"}})
		wantRefusal(t, client.next(), 1, "invalid_request_error", "session_input_limit_exceeded")
		client.ended(1008, "session_input_limit_exceeded")
		if outcome := g.finished(); outcome.StatusCode != 400 || outcome.ErrorType != "invalid_request_error" {
			t.Errorf("outcome = %+v", outcome)
		}
		if got := g.audio.got(); len(got) != 2 {
			t.Errorf("the provider got %d events", len(got))
		}
	})
}

// Malformed events count, too: they are work for the gateway.
func TestLargeMessagesEndTheSession(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		client := g.talk()
		client.next()
		go func() { _ = client.conn.WriteMessage(websocket.TextMessage, make([]byte, maxMessageBytes+1)) }()
		client.ended(1009, "")
		if outcome := g.finished(); outcome.StatusCode != 400 {
			t.Errorf("outcome = %+v", outcome)
		}
	})
}

func TestProviderFailures(t *testing.T) {
	for name, test := range map[string]struct {
		events []event
		hangUp bool
		code   int
		reason string
		status int
		kind   string
		cost   int
	}{
		"failed answer":     {[]event{failed("a", "rate_limit_error", used(2))}, false, 0, "", 502, "rate_limit_error", 2},
		"incomplete answer": {[]event{failed("a", "response_incomplete", used(2))}, false, 0, "", 101, "", 2},
		"refused event":     {[]event{completed("a", 1), failed("", "invalid_request_error", nil)}, false, 0, "", 101, "", 1},
		"goes away":         {[]event{completed("a", 1)}, true, 1000, "the provider ended the session", 101, "", 1},
		"breaks down":       {[]event{failed("a", "provider_error", nil)}, true, 1011, "the provider ended the session", 502, "provider_error", oneAnswer},
		"nameless answer":   {[]event{completed("a", 1), created("")}, false, 1011, "provider_invalid_response", 502, "provider_error", 1},
		"endless answer":    {[]event{created("a"), {Type: "response.text.delta", ResponseID: "a", Text: strings.Repeat("x", maxOutputTextBytes+1)}}, false, 1011, "session_output_limit_exceeded", 502, "provider_error", oneAnswer},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, nil)
				g.audio.respond = func(got command) error {
					if got.Type == request.Type {
						g.audio.say(test.events...)
						if test.hangUp {
							close(g.audio.events)
						}
					}
					return nil
				}
				client := g.talk()
				client.send(request)
				client.next()
				for range test.events[:len(test.events)-1] {
					client.next()
				}
				last := client.next()
				if strings.HasSuffix(test.reason, "_exceeded") || strings.HasPrefix(test.reason, "provider_") {
					wantRefusal(t, last, 1, test.kind, test.reason)
				}
				if test.code == 0 {
					client.send(goodbye)
					client.ended(1000, "")
				} else {
					client.ended(test.code, test.reason)
				}
				if outcome := g.finished(); outcome.StatusCode != test.status || outcome.ErrorType != test.kind {
					t.Errorf("outcome = %+v", outcome)
				}
				if reported := len(g.errors) > 0; reported != (test.status == 502) {
					t.Errorf("the access log gets %v", g.errors)
				}
				if test.status == 502 {
					g.assertMetric(fmt.Sprintf(`polaris_provider_errors_total{error_type="%s",provider="openai"} 1`, test.kind))
				}
				g.assertState(fmt.Sprintf("completed, %d", test.cost))
			})
		})
	}
}

func TestSessionsThatCannotBegin(t *testing.T) {
	for name, test := range map[string]struct {
		breaks func(g *gateway)
		status int
		code   string
		state  string
	}{
		"claim refused":      {func(g *gateway) { g.sessions.claimErr = durablesession.ErrConflict }, 401, "session_not_found", "issued"},
		"claims unreachable": {func(g *gateway) { g.sessions.claimErr = errors.New("down") }, 503, "store_unavailable", "issued"},
		"no records":         {func(g *gateway) { g.handler.deps.Sessions = nil }, 503, "session_authority_unavailable", "issued"},
		"no budgets":         {func(g *gateway) { g.handler.deps.Budgets = nil }, 503, "budget_authority_unavailable", "failed, 0"},
		"dispatch not saved": {func(g *gateway) { g.budget.dispatchErr = errors.New("down") }, 503, "budget_dispatch_failed", "failed, 0"},
		"provider refuses":   {func(g *gateway) { g.audio.absent = apierror.InvalidRequest("bad_voice", "voice", "No.") }, 400, "bad_voice", "failed, 0"},
		"provider is away":   {func(g *gateway) { g.audio.absent = errors.New("no route") }, 502, "provider_transport_error", "failed, 0"},
		"model removed": {func(g *gateway) {
			cfg := *g.holder.Current().Config
			cfg.Providers = nil
			registry, _, err := provider.New(&cfg)
			if err != nil {
				g.t.Fatal(err)
			}
			g.holder.Swap(&cfg, registry)
		}, 409, "session_authority_unavailable", "released"},
		"certification lost": {func(g *gateway) {
			cfg := *g.holder.Current().Config
			cfg.Manifests.Enabled, cfg.Manifests.Directory = true, "../../../config/provider-manifests"
			registry, _, err := provider.New(&cfg)
			if err != nil {
				g.t.Fatal(err)
			}
			g.holder.Swap(&cfg, registry)
		}, 503, "provider_operation_ineligible", "released"},
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateway(t, nil)
				session := g.mustCreate(audioPath, audioBody)
				test.breaks(g)
				g.refused(session, test.status, test.code)
				g.finished()
				g.assertState(test.state)
				if g.audio.sessions != 0 {
					t.Error("a session with the provider is open")
				}
			})
		})
	}
}

// What the session cost must be recorded even if the gateway has a bug.
func TestPanicsAreRecorded(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.audio.respond = func(got command) error {
			if got.Type == request.Type {
				panic("oops")
			}
			return nil
		}
		client := g.talk()
		client.next()
		client.send(request)
		wantRefusal(t, client.next(), 1, "internal_error", "internal_error")
		client.ended(1011, "internal_error")
		if outcome := g.finished(); outcome.StatusCode != 500 || outcome.ErrorType != "internal_error" {
			t.Errorf("outcome = %+v", outcome)
		}
		g.assertState(fmt.Sprintf("completed, %d", oneAnswer))
		if len(g.errors) != 1 || g.errors[0].Error() != "panic: oops" {
			t.Errorf("errors = %v", g.errors)
		}
	})
}

func TestPanicsEndTheConnection(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.audio.defect = "oops" // for the goroutine that writes to the client
		client := g.talk()
		client.expect(modality.AudioServerEventSessionCreated)
		select {
		case event, open := <-client.events:
			if open {
				t.Errorf("event = %+v", event)
			}
		case <-time.After(time.Minute):
			t.Error("the connection is still open")
		}
		g.finished()
		if len(g.errors) != 1 || g.errors[0].Error() != "panic: oops" {
			t.Errorf("errors = %v", g.errors)
		}
	})
}

func TestFailedSettlementsAreOnlyLogged(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		g.sessions.close = errors.New("down")
		client := g.talk()
		client.send(goodbye)
		client.expect("session.created")
		client.ended(1000, "")
		if outcome := g.finished(); outcome.StatusCode != 101 {
			t.Errorf("outcome = %+v", outcome)
		}
	})
}

// A model without prices has a configured reservation. Whatever the provider then
// reports has no price either.
func TestSessionsWithoutPrices(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, func(cfg *config.Config) {
			cfg.ControlPlane.Admission.OperationReservations = map[string]int64{"realtime": 777}
		})
		g.holder.SwapPricing(oneNano{unknown: true})
		g.answers([]event{completed("a", 1)}, []event{completed("b", 1)})
		client := g.talk()
		client.next()
		for range 2 {
			client.send(request)
			client.expect("response.completed")
		}
		client.send(goodbye)
		g.finished()
		g.assertState("completed, 777")

		// A price that appears later does not change what the session was promised.
		session := g.mustCreate(audioPath, audioBody)
		g.holder.SwapPricing(oneNano{})
		client = join[command, event](g, session)
		client.next()
		g.answers([]event{completed("a", 1)}, []event{completed("b", 1)})
		for range 2 {
			client.send(request)
			client.expect("response.completed")
		}
		client.send(goodbye)
		g.finished()
		g.assertState("completed, 777")
		if len(g.budget.charges()) != 0 {
			t.Errorf("charges = %d", g.budget.charges())
		}
	})
}

// The reservation of a session is the price of the longest answer, so the provider has to
// know how long that is.
func TestProviderKeepsToTheLimitOfTheReservation(t *testing.T) {
	commands := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := new(websocket.Upgrader).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = socket.Close() }()
		_ = socket.WriteJSON(map[string]any{"type": "session.created", "session": map[string]any{}})
		var command map[string]any
		if err := socket.ReadJSON(&command); err != nil {
			t.Error(err)
		}
		commands <- command
		for err == nil { // The client has more to send, and would fail if this side hung up now.
			_, _, err = socket.ReadMessage()
		}
	}))
	defer server.Close()
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{"openai": {APIKey: "key", BaseURL: server.URL, Models: map[string]config.ModelConfig{"realtime-test": {
		Modality: modality.ModalityAudio, Capabilities: []modality.Capability{modality.CapabilityAudioInput, modality.CapabilityAudioOutput},
		MaxOutputTokens: 100, Voices: []string{"alloy"},
		RealtimeSession: config.AudioRealtimeConfig{Transport: "openai_realtime", Model: "realtime-test", URL: "ws" + strings.TrimPrefix(server.URL, "http")},
	}}}}
	registry, _, err := provider.New(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	resolution, err := registry.Resolve(audioModel, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := connectAudio(t.Context(), registry, resolution.Model, modality.AudioSessionConfig{Model: audioModel, Voice: "alloy"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	for _, event := range []modality.AudioClientEvent{
		{Type: modality.AudioClientEventInputText, Text: "hello"},
		{Type: modality.AudioClientEventResponseCreate}, // which makes the connection
	} {
		if err := session.Send(event); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case command := <-commands:
		if settings, _ := command["session"].(map[string]any); settings["max_output_tokens"] != 100.0 {
			t.Errorf("the provider was told %v", command)
		}
	case <-time.After(10 * time.Second):
		t.Error("the provider was told nothing")
	}
}

// A session keeps the price at which its budget was reserved.
func TestSessionsKeepTheirPrice(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, func(cfg *config.Config) {
			openai := cfg.Providers["openai"]
			openai.PricingTier, openai.PricingDeployment = "priority", "eu"
			cfg.Providers["openai"] = openai
		})
		session := g.mustCreate(audioPath, audioBody)
		cfg := *g.holder.Current().Config
		openai := cfg.Providers["openai"]
		openai.PricingTier, openai.PricingDeployment = "standard", "us"
		cfg.Providers = map[string]config.ProviderConfig{"openai": openai}
		registry, _, err := provider.New(&cfg)
		if err != nil {
			t.Fatal(err)
		}
		g.holder.Swap(&cfg, registry)
		client := join[command, event](g, session)
		client.send(goodbye)
		if outcome := g.finished(); outcome.Tier != "priority" || outcome.Deployment != "eu" {
			t.Errorf("outcome = %+v", outcome)
		}
	})
}

func TestSlowClientsDoNotBlockForever(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateway(t, nil)
		session := g.mustCreate(audioPath, audioBody)
		conn, _, err := g.dial(session)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		time.Sleep(writeWait + time.Second) // The client does not read a single event.
		if outcome := g.finished(); outcome.StatusCode != 499 {
			t.Errorf("outcome = %+v", outcome)
		}
		g.assertState("completed, 0")
	})
}
