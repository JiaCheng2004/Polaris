package conversation

import (
	"errors"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
)

func TestSinkWritesEvents(t *testing.T) {
	out, recorder := testSink()
	for _, write := range []error{
		out.json("message_start", map[string]int{"a": 1}),
		out.event("", []byte("[DONE]")),
		out.event("raw", []byte("{\n\"a\": 1\r\n}")),
	} {
		if write != nil {
			t.Fatal(write)
		}
	}
	want := "event: message_start\ndata: {\"a\":1}\n\ndata: [DONE]\n\nevent: raw\ndata: {\ndata: \"a\": 1\ndata: }\n\n"
	if got := recorder.Body.String(); got != want || out.sent != 3 {
		t.Errorf("wrote %q (%d events), want %q", got, out.sent, want)
	}
	for name, want := range map[string]string{
		"Content-Type": "text/event-stream; charset=utf-8", "Cache-Control": "no-cache, no-transform", "X-Accel-Buffering": "no",
		"Connection": "", // HTTP/2 forbids it
	} {
		if got := recorder.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if !recorder.Flushed {
		t.Error("the events were not flushed")
	}
	if err := out.json("", func() {}); err == nil {
		t.Error("a document that is no JSON was accepted")
	}
}

func TestSinkReportsThatTheCallerHasGone(t *testing.T) {
	c, _ := gin.CreateTestContext(brokenWriter{httptest.NewRecorder()})
	out := openSink(c)
	var failure *writeError
	if err := out.event("", []byte("{}")); !errors.As(err, &failure) || errors.Unwrap(err) == nil {
		t.Errorf("error = %v", err)
	}
	if out.sent != 0 {
		t.Errorf("counted %d events", out.sent)
	}
}

func TestSinkStaysQuietWhileEventsFlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, recorder := testSink()
		time.Sleep(heartbeatInterval - time.Second)
		if next, err := out.keepAlive(); next != time.Second || err != nil || recorder.Body.Len() != 0 {
			t.Errorf("keepAlive() = %v, %v and wrote %q", next, err, recorder.Body)
		}
		time.Sleep(time.Second)
		if next, err := out.keepAlive(); next != heartbeatInterval || err != nil || recorder.Body.String() != ": keep-alive\n\n" {
			t.Errorf("keepAlive() = %v, %v and wrote %q", next, err, recorder.Body)
		}
		if out.sent != 0 {
			t.Error("a heartbeat counts as an event")
		}
	})
}
