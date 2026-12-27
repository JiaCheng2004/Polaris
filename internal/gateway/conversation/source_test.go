package conversation

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/gin-gonic/gin"
)

func chunkSource(events <-chan modality.ChatChunk) *source[modality.ChatChunk] {
	normal := &normalizer{provider: "acme", model: "acme/large", id: "chatcmpl-req"}
	return &source[modality.ChatChunk]{provider: "acme", events: events, inspect: normal.chunk, last: normal.end}
}

// Until a stream has produced output another target can answer, so nothing may be
// committed before that. But the caller must not wait for ever either.
func TestSourceWaitsForOutput(t *testing.T) {
	starting := delta(modality.ChatDelta{Role: "assistant"})
	for name, test := range map[string]struct {
		send func(chan<- modality.ChatChunk)
		held int
		wait time.Duration
	}{
		"text": {func(events chan<- modality.ChatChunk) {
			events <- starting
			time.Sleep(10 * time.Second)
			events <- says("Hi")
			events <- says("not read yet")
		}, 2, 10 * time.Second},
		"the end": {func(events chan<- modality.ChatChunk) { events <- ends("stop") }, 1, 0},
		"many announcements": {func(events chan<- modality.ChatChunk) {
			for range maxHeldEvents + 1 {
				events <- starting
			}
		}, maxHeldEvents, 0},
		"a long silence after the first event": {func(events chan<- modality.ChatChunk) {
			time.Sleep(time.Minute) // the timeouts of the provider decide about that
			events <- starting
		}, 1, time.Minute + maxHoldTime},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				events := make(chan modality.ChatChunk, 100)
				go test.send(events)
				s := chunkSource(events)
				began := time.Now()
				if err := s.open(t.Context()); err != nil {
					t.Fatal(err)
				}
				if waited := time.Since(began); len(s.held) != test.held || waited != test.wait {
					t.Errorf("held %d events after %v, want %d after %v", len(s.held), waited, test.held, test.wait)
				}
			})
		})
	}
}

func TestSourceRefusesWhatHasNoOutput(t *testing.T) {
	overloaded := errors.New("overloaded")
	for name, test := range map[string]struct {
		chunks []modality.ChatChunk
		code   string
	}{
		"nothing":            {nil, "provider_incomplete_stream"},
		"only announcements": {[]modality.ChatChunk{delta(modality.ChatDelta{Role: "assistant"})}, "provider_incomplete_stream"},
		"only usage":         {[]modality.ChatChunk{{Usage: &modality.Usage{PromptTokens: 1}}}, "provider_incomplete_stream"},
		"an empty chunk":     {[]modality.ChatChunk{{}}, "provider_stream_error"},
		"an error":           {[]modality.ChatChunk{delta(modality.ChatDelta{Role: "assistant"}), {Err: overloaded}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			events := make(chan modality.ChatChunk, len(test.chunks))
			for _, chunk := range test.chunks {
				events <- chunk
			}
			close(events)
			err := chunkSource(events).open(t.Context())
			if test.code == "" {
				if !errors.Is(err, overloaded) {
					t.Errorf("error = %v", err)
				}
				return
			}
			assertError(t, err, 502, test.code, "")
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := chunkSource(make(chan modality.ChatChunk)).open(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v while a cancelled request waits", err)
	}
	closed := make(chan modality.ChatChunk)
	close(closed) // as a decoder does when the request is over
	if err := chunkSource(closed).open(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v after the request was cancelled", err)
	}
}

func testSink() (*sink, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	return openSink(c), recorder
}

func TestRelayKeepsTheConnectionAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, recorder := testSink()
		events := make(chan modality.ChatChunk)
		s := chunkSource(events)
		go func() {
			events <- says("Hi")
			time.Sleep(heartbeatInterval - time.Second)
			events <- says("!") // in time, so the next heartbeat moves
			time.Sleep(2*heartbeatInterval + time.Second)
			events <- ends("stop")
			close(events)
		}()
		if err := s.open(t.Context()); err != nil {
			t.Fatal(err)
		}
		err := s.relay(t.Context(), out, func(chunk modality.ChatChunk) error { return out.json("", chunk.Choices[0].Delta.Content) })
		if err != nil {
			t.Fatal(err)
		}
		const heartbeat = ": keep-alive\n\n"
		if got, want := recorder.Body.String(), "data: \"Hi\"\n\ndata: \"!\"\n\n"+heartbeat+heartbeat+"data: \"\"\n\n"; got != want {
			t.Errorf("relayed %q, want %q", got, want)
		}
		if out.sent != 3 {
			t.Errorf("counted %d events, want 3 without the heartbeats", out.sent)
		}
	})
}

func TestRelayEnds(t *testing.T) {
	refused := errors.New("refused")
	overloaded := errors.New("overloaded")
	accept := func(modality.ChatChunk) error { return nil }
	open := func(t *testing.T, events chan modality.ChatChunk) *source[modality.ChatChunk] {
		s := chunkSource(events)
		if err := s.open(t.Context()); err != nil {
			t.Fatal(err)
		}
		return s
	}
	filled := func(chunks ...modality.ChatChunk) chan modality.ChatChunk {
		events := make(chan modality.ChatChunk, 10)
		for _, chunk := range chunks {
			events <- chunk
		}
		return events
	}

	t.Run("when an event is refused", func(t *testing.T) {
		out, _ := testSink()
		for _, refusable := range []int{1, 2} { // one that was held, and a later one
			n := 0
			err := open(t, filled(says("a"), says("b"))).relay(t.Context(), out, func(modality.ChatChunk) error {
				if n++; n == refusable {
					return refused
				}
				return nil
			})
			if !errors.Is(err, refused) || n != refusable {
				t.Errorf("error = %v after %d events", err, n)
			}
		}
	})
	t.Run("when the provider fails", func(t *testing.T) {
		out, _ := testSink()
		if err := open(t, filled(says("a"), modality.ChatChunk{Err: overloaded})).relay(t.Context(), out, accept); !errors.Is(err, overloaded) {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("when the caller has gone", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			out, recorder := testSink()
			ctx, cancel := context.WithCancel(t.Context())
			s := open(t, filled(says("a")))
			time.AfterFunc(time.Second, cancel)
			if err := s.relay(ctx, out, accept); !errors.Is(err, context.Canceled) {
				t.Errorf("error = %v", err)
			}
			if recorder.Body.Len() != 0 {
				t.Errorf("wrote %q", recorder.Body)
			}
		})
	})
	t.Run("when the request was cancelled and the stream just closes", func(t *testing.T) {
		out, _ := testSink()
		events := filled(says("a"))
		s := open(t, events)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		close(events)
		if err := s.relay(ctx, out, accept); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("when a heartbeat cannot be written", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, _ := gin.CreateTestContext(brokenWriter{httptest.NewRecorder()})
			var failure *writeError
			if err := open(t, filled(says("a"))).relay(t.Context(), openSink(c), accept); !errors.As(err, &failure) || !strings.Contains(err.Error(), "broken pipe") {
				t.Errorf("error = %v", err)
			}
		})
	})
}

// brokenWriter is a connection that the caller has closed.
type brokenWriter struct{ *httptest.ResponseRecorder }

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestNativeEventsMustSayWhatTheyAre(t *testing.T) {
	inspect := inspectNative("acme")
	event := func(name, payload string) *modality.NativeJSONStreamEvent {
		return &modality.NativeJSONStreamEvent{Event: name, Payload: []byte(payload)}
	}
	for name, broken := range map[string]*modality.NativeJSONStreamEvent{
		"no type":          event("response.created", `{"response":{}}`),
		"blank type":       event(" ", `{"type":" "}`),
		"no name":          event("", `{"type":"response.created"}`),
		"another name":     event("response.completed", `{"type":"response.created"}`),
		"not an object":    event("ping", `[]`),
		"not JSON":         event("ping", `{`),
		"nothing":          event("ping", ``),
		"type of any kind": event("1", `{"type":1}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := inspect(broken)
			assertError(t, err, 502, "provider_stream_error", "")
		})
	}
	overloaded := errors.New("overloaded")
	if _, err := inspect(&modality.NativeJSONStreamEvent{Err: overloaded}); !errors.Is(err, overloaded) {
		t.Errorf("error = %v", err)
	}
	for kind, want := range map[string]weight{
		"message_start": weightStartup, "content_block_start": weightStartup, "ping": weightStartup, "content_block_delta": weightOutput, "message_stop": weightOutput,
		"response.created": weightStartup, "response.in_progress": weightStartup, "response.output_item.added": weightStartup,
		"response.output_text.delta": weightOutput, "response.completed": weightOutput, "something.new": weightOutput,
	} {
		if got, err := inspect(event(kind, `{"type":"`+kind+`"}`)); got != want || err != nil {
			t.Errorf("%s weighs %d (%v), want %d", kind, got, err, want)
		}
	}
}
