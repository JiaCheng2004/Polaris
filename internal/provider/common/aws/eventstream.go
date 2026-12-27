// Package aws implements the parts of the AWS protocols that Polaris uses:
// request signatures and the event-stream framing of streamed responses.
package aws

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

const (
	preludeLength     = 12
	checksumLength    = 4
	minMessageSize    = preludeLength + checksumLength
	maxMessageSize    = 4 << 20
	messageTypeHeader = ":message-type"
)

// Message is one event-stream message. AWS names the event in a header and puts
// only that event's members in the payload, so neither is meaningful alone.
type Message struct {
	// Headers holds the string-valued headers; no other type is defined for them.
	Headers map[string]string
	Payload []byte
}

// Event returns the name of a normal event, or "" for an exception or error.
func (m Message) Event() string {
	if kind := m.Headers[messageTypeHeader]; kind != "" && kind != "event" {
		return ""
	}
	return m.Headers[":event-type"]
}

// Exception returns the name of a modeled exception or unmodeled error, or "".
func (m Message) Exception() string {
	switch m.Headers[messageTypeHeader] {
	case "exception":
		return m.Headers[":exception-type"]
	case "error":
		return m.Headers[":error-code"]
	default:
		return ""
	}
}

// DecodeEventStream calls fn for every message until the stream ends cleanly.
func DecodeEventStream(r io.Reader, fn func(Message) error) error {
	for {
		message, err := ReadMessage(r)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := fn(message); err != nil {
			return err
		}
	}
}

// ReadMessage reads one message. It returns io.EOF only at a message boundary;
// a stream cut inside a message is io.ErrUnexpectedEOF.
func ReadMessage(r io.Reader) (Message, error) {
	var prelude [preludeLength]byte
	if _, err := io.ReadFull(r, prelude[:]); err != nil {
		return Message{}, err
	}
	totalSize := binary.BigEndian.Uint32(prelude[0:4])
	headersSize := binary.BigEndian.Uint32(prelude[4:8])
	if crc32.ChecksumIEEE(prelude[:8]) != binary.BigEndian.Uint32(prelude[8:]) {
		return Message{}, errors.New("invalid AWS event stream prelude CRC")
	}
	if totalSize < minMessageSize || totalSize > maxMessageSize {
		return Message{}, fmt.Errorf("invalid AWS event stream message size %d", totalSize)
	}
	if headersSize > totalSize-minMessageSize {
		return Message{}, fmt.Errorf("invalid AWS event stream headers size %d", headersSize)
	}

	body := make([]byte, totalSize-preludeLength)
	if _, err := io.ReadFull(r, body); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return Message{}, err
	}
	content, checksum := body[:len(body)-checksumLength], body[len(body)-checksumLength:]
	if crc32.Update(crc32.ChecksumIEEE(prelude[:]), crc32.IEEETable, content) != binary.BigEndian.Uint32(checksum) {
		return Message{}, errors.New("invalid AWS event stream message CRC")
	}
	headers, err := decodeHeaders(content[:headersSize])
	if err != nil {
		return Message{}, err
	}
	return Message{Headers: headers, Payload: content[headersSize:]}, nil
}

// headerValueSizes lists the fixed sizes of header value types 0 through 9. The
// variable-length types carry a two-byte length prefix instead.
var headerValueSizes = [...]int{0: 0, 1: 0, 2: 1, 3: 2, 4: 4, 5: 8, 6: -1, 7: -1, 8: 8, 9: 16}

const stringHeaderType = 7

func decodeHeaders(encoded []byte) (map[string]string, error) {
	malformed := errors.New("malformed AWS event stream headers")
	take := func(size int) ([]byte, bool) {
		if size > len(encoded) {
			return nil, false
		}
		taken := encoded[:size]
		encoded = encoded[size:]
		return taken, true
	}

	headers := map[string]string{}
	for len(encoded) > 0 {
		nameSize, _ := take(1)
		name, ok := take(int(nameSize[0]))
		if !ok {
			return nil, malformed
		}
		kind, ok := take(1)
		if !ok || int(kind[0]) >= len(headerValueSizes) {
			return nil, malformed
		}
		size := headerValueSizes[kind[0]]
		if size < 0 {
			prefix, ok := take(2)
			if !ok {
				return nil, malformed
			}
			size = int(binary.BigEndian.Uint16(prefix))
		}
		value, ok := take(size)
		if !ok {
			return nil, malformed
		}
		if kind[0] == stringHeaderType {
			headers[string(name)] = string(value)
		}
	}
	return headers, nil
}
