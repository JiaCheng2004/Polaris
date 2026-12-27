package transport

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
)

// DefaultMaxSSEEventBytes bounds one provider event while allowing large tool
// arguments. A stream may contain any number of individually bounded events.
const DefaultMaxSSEEventBytes = 4 << 20

// ErrSSEEventTooLarge identifies an event that crossed its allocation limit.
var ErrSSEEventTooLarge = errors.New("SSE event exceeds byte limit")

// SSEFrame is one server-sent-events frame: an optional event name and the
// concatenated data payload.
type SSEFrame struct {
	Event string
	Data  string
}

// SSEReader parses a text/event-stream body into frames. It is modality-neutral:
// callers translate the JSON in Data into their own types. A last event without
// the empty line that ends it counts too, because some servers leave it out.
type SSEReader struct {
	r        *bufio.Reader
	maxBytes int
	bytes    int // of the current event
	event    string
	data     []string
}

// NewSSEReader reads events of up to DefaultMaxSSEEventBytes from r.
func NewSSEReader(r io.Reader) *SSEReader {
	return NewSSEReaderWithLimit(r, DefaultMaxSSEEventBytes)
}

// NewSSEReaderWithLimit reads events of up to maxBytes from r. The limit covers
// all lines of an event, including the ones that have no meaning.
func NewSSEReaderWithLimit(r io.Reader, maxBytes int) *SSEReader {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxSSEEventBytes
	}
	return &SSEReader{r: bufio.NewReaderSize(r, 8<<10), maxBytes: maxBytes}
}

// Next returns the next frame, or io.EOF at the end of the stream.
func (s *SSEReader) Next() (SSEFrame, error) {
	for {
		line, err := s.readLine()
		if err != nil && err != io.EOF {
			return SSEFrame{}, err
		}
		if line == "" {
			if frame, complete := s.flush(); complete {
				return frame, nil
			}
			if err != nil {
				return SSEFrame{}, err
			}
			continue
		}
		// Comments, which begin with a colon, and other fields have no meaning here.
		switch field, value, _ := strings.Cut(line, ":"); field {
		case "data":
			s.data = append(s.data, strings.TrimSpace(value))
		case "event":
			s.event = strings.TrimSpace(value)
		}
	}
}

// readLine returns the next line without its end, or io.EOF without any text.
func (s *SSEReader) readLine() (string, error) {
	var line strings.Builder
	for {
		fragment, more, err := s.r.ReadLine()
		if err == io.EOF && line.Len() > 0 {
			return line.String(), nil
		}
		if err != nil {
			return "", err
		}
		s.bytes += len(fragment)
		if s.bytes > s.maxBytes {
			return "", fmt.Errorf("%w: limit=%d", ErrSSEEventTooLarge, s.maxBytes)
		}
		_, _ = line.Write(fragment)
		if !more {
			return line.String(), nil
		}
	}
}

// flush ends the current event. An event without data is dropped, as the SSE
// specification requires.
func (s *SSEReader) flush() (SSEFrame, bool) {
	frame := SSEFrame{Event: s.event, Data: strings.Join(s.data, "\n")}
	complete := len(s.data) > 0
	s.event, s.data, s.bytes = "", nil, 0
	return frame, complete
}
