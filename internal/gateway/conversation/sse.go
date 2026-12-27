package conversation

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
)

// heartbeatInterval is how long a stream may be silent. Proxies commonly close a
// connection after 30 to 60 seconds without data.
const heartbeatInterval = 15 * time.Second

// sink writes server-sent events to the caller.
type sink struct {
	writer    gin.ResponseWriter
	interval  time.Duration // of heartbeats
	frame     bytes.Buffer
	sent      uint64 // events, not counting heartbeats
	lastWrite time.Time
}

func openSink(c *gin.Context) *sink {
	header := c.Writer.Header()
	header.Set("Content-Type", "text/event-stream; charset=utf-8")
	header.Set("Cache-Control", "no-cache, no-transform")
	header.Set("X-Accel-Buffering", "no")
	return &sink{
		writer:    c.Writer,
		interval:  heartbeatInterval,
		lastWrite: time.Now(),
	}
}

// json writes one event with a JSON document. The name may be empty.
func (s *sink) json(name string, document any) error {
	payload, err := json.Marshal(document)
	if err != nil {
		return err
	}
	return s.event(name, payload)
}

// event writes one event.
func (s *sink) event(name string, payload []byte) error {
	s.frame.Reset()
	if name != "" {
		s.frame.WriteString("event: ")
		s.frame.WriteString(name)
		s.frame.WriteByte('\n')
	}
	for line := range bytes.Lines(payload) {
		s.frame.WriteString("data: ")
		s.frame.Write(bytes.TrimRight(line, "\r\n"))
		s.frame.WriteByte('\n')
	}
	s.frame.WriteByte('\n')
	if err := s.flush(); err != nil {
		return err
	}
	s.sent++
	return nil
}

// keepAlive writes a comment, which clients ignore, if nothing has been written for
// an interval. It returns when to call it again.
func (s *sink) keepAlive() (time.Duration, error) {
	if silent := time.Since(s.lastWrite); silent < s.interval {
		return s.interval - silent, nil
	}
	s.frame.Reset()
	s.frame.WriteString(": keep-alive\n\n")
	return s.interval, s.flush()
}

// flush sends the frame. If that fails, the server cancels the request, and the next
// write reports it.
func (s *sink) flush() error {
	if _, err := s.writer.Write(s.frame.Bytes()); err != nil {
		return &writeError{err}
	}
	s.writer.Flush()
	s.lastWrite = time.Now()
	return nil
}

// writeError is a failure to send something to the caller.
type writeError struct{ cause error }

func (e *writeError) Error() string { return "write to the caller: " + e.cause.Error() }
func (e *writeError) Unwrap() error { return e.cause }
