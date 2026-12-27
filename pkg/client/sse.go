package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
)

const maxSSEEventBytes = 16 << 20

var errSSEEventTooLarge = fmt.Errorf("sse event exceeds %d bytes", maxSSEEventBytes)

// eventStream reads the server-sent events of one response. The streams of the
// individual protocols embed it.
type eventStream struct {
	resp   *http.Response
	reader *bufio.Reader
	err    error
	closed bool
	// mayEnd is set while the protocol allows the stream to end.
	mayEnd bool
	// ended is set once the final event of the protocol has been read.
	ended bool
}

func (c *Client) openEventStream(ctx context.Context, path string, body any) (eventStream, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return eventStream{}, fmt.Errorf("marshal JSON body: %w", err)
	}
	resp, err := c.open(ctx, call{
		method: http.MethodPost, url: c.endpoint(path, nil), accept: "text/event-stream",
		contentType: "application/json", body: bytes.NewReader(payload),
	})
	if err != nil {
		return eventStream{}, err
	}
	contentType := resp.Header.Get("Content-Type")
	if mediaType, _, err := mime.ParseMediaType(contentType); err != nil || mediaType != "text/event-stream" {
		_ = resp.Body.Close()
		return eventStream{}, responseError(resp, fmt.Errorf("unexpected stream response Content-Type %q", contentType))
	}
	return newEventStream(resp), nil
}

func newEventStream(resp *http.Response) eventStream {
	return eventStream{resp: resp, reader: bufio.NewReader(resp.Body)}
}

// Err returns the error that ended the stream, or nil if the protocol completed.
// It is an [*APIError] if the gateway reported the error, and otherwise a
// [*RequestError].
func (s *eventStream) Err() error { return s.err }

// Close stops the stream and releases its connection. A stream that has ended is
// already closed. To stop a stream from another goroutine, cancel its context.
func (s *eventStream) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.resp.Body.Close()
}

// fail ends the stream with err. It returns false, the result of Next.
func (s *eventStream) fail(err error) bool {
	if _, ok := errors.AsType[*APIError](err); !ok {
		err = responseError(s.resp, err)
	}
	s.err = err
	_ = s.Close()
	return false
}

// next decodes the next event of a compatibility protocol. It returns false at
// the end of the stream and after an error.
func (s *eventStream) next(event any) bool {
	data, ok := s.read()
	if !ok {
		return false
	}
	if apiErr := decodeStreamError(s.resp, data); apiErr != nil {
		return s.fail(apiErr)
	}
	if err := json.Unmarshal(data, event); err != nil {
		return s.fail(fmt.Errorf("decode stream event: %w", err))
	}
	return true
}

// read returns the data of the next event. Some protocols end with a [DONE]
// marker and others with the response, so both are accepted everywhere.
func (s *eventStream) read() ([]byte, bool) {
	if s.closed {
		return nil, false
	}
	if s.ended {
		_ = s.Close()
		return nil, false
	}
	data, err := readSSEData(s.reader)
	switch atEnd := err == io.EOF || string(data) == "[DONE]"; {
	case atEnd && s.mayEnd:
		_ = s.Close()
		return nil, false
	case atEnd:
		return nil, s.fail(fmt.Errorf("stream ended before its final event: %w", io.ErrUnexpectedEOF))
	case err != nil:
		return nil, s.fail(fmt.Errorf("read stream: %w", err))
	default:
		return data, true
	}
}

// readSSEData returns the data of the next event that has any. It returns io.EOF
// at the end of the stream.
func readSSEData(reader *bufio.Reader) ([]byte, error) {
	var lines [][]byte
	remaining := maxSSEEventBytes
	for {
		line, err := readBoundedSSELine(reader, remaining)
		if err != nil && err != io.EOF {
			return nil, err
		}
		remaining -= len(line)
		line = bytes.TrimRight(line, "\r\n")
		if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			lines = append(lines, bytes.TrimPrefix(value, []byte(" ")))
		}
		if len(line) > 0 && err == nil {
			continue
		}
		if data := bytes.TrimSpace(bytes.Join(lines, []byte("\n"))); len(data) > 0 {
			return data, nil
		}
		if err != nil {
			return nil, err
		}
		lines, remaining = nil, maxSSEEventBytes
	}
}

func readBoundedSSELine(reader *bufio.Reader, remaining int) ([]byte, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(fragment) > remaining-len(line) {
			return nil, errSSEEventTooLarge
		}
		line = append(line, fragment...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}
