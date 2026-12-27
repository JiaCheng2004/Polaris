// Package awstest encodes AWS event-stream messages for adapter tests.
package awstest

import (
	"encoding/binary"
	"hash/crc32"
)

// Event encodes a normal event the way AWS sends it: the name in a header and
// the unwrapped event members in the payload.
func Event(name string, payload string) []byte {
	return Frame([]byte(payload), ":event-type", name, ":content-type", "application/json", ":message-type", "event")
}

// Exception encodes a modeled exception.
func Exception(name string, payload string) []byte {
	return Frame([]byte(payload), ":exception-type", name, ":content-type", "application/json", ":message-type", "exception")
}

// Frame encodes one message with string headers given as name, value pairs.
func Frame(payload []byte, headers ...string) []byte {
	var encoded []byte
	for index := 0; index+1 < len(headers); index += 2 {
		name, value := headers[index], headers[index+1]
		encoded = append(encoded, byte(len(name)))
		encoded = append(encoded, name...)
		encoded = append(encoded, 7)
		encoded = binary.BigEndian.AppendUint16(encoded, uint16(len(value)))
		encoded = append(encoded, value...)
	}

	frame := binary.BigEndian.AppendUint32(nil, uint32(16+len(encoded)+len(payload)))
	frame = binary.BigEndian.AppendUint32(frame, uint32(len(encoded)))
	frame = binary.BigEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame))
	frame = append(frame, encoded...)
	frame = append(frame, payload...)
	return binary.BigEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame))
}
