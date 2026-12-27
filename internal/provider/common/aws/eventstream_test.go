package aws_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/provider/common/aws"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/aws/awstest"
)

func TestReadMessageReturnsHeadersAndPayload(t *testing.T) {
	t.Parallel()

	const payload = `{"role":"assistant"}`
	message, err := aws.ReadMessage(bytes.NewReader(awstest.Event("messageStart", payload)))
	if err != nil {
		t.Fatalf("ReadMessage() error = %v", err)
	}
	if message.Event() != "messageStart" || message.Exception() != "" || string(message.Payload) != payload {
		t.Fatalf("message = event %q exception %q payload %s", message.Event(), message.Exception(), message.Payload)
	}

	exception, err := aws.ReadMessage(bytes.NewReader(awstest.Exception("throttlingException", `{"message":"slow down"}`)))
	if err != nil {
		t.Fatalf("ReadMessage() error = %v", err)
	}
	if exception.Event() != "" || exception.Exception() != "throttlingException" {
		t.Fatalf("exception = event %q exception %q", exception.Event(), exception.Exception())
	}
}

func TestReadMessageDistinguishesCleanEOFFromTruncation(t *testing.T) {
	t.Parallel()

	if _, err := aws.ReadMessage(bytes.NewReader(nil)); !errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("empty reader error = %v, want clean EOF", err)
	}
	frame := awstest.Event("messageStart", `{"role":"assistant"}`)
	for size := 1; size < len(frame); size++ {
		if _, err := aws.ReadMessage(bytes.NewReader(frame[:size])); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("%d of %d bytes: error = %v, want unexpected EOF", size, len(frame), err)
		}
	}
}

func TestReadMessageRejectsCorruption(t *testing.T) {
	t.Parallel()

	frame := awstest.Event("messageStart", `{"role":"assistant"}`)
	for position := range frame {
		corrupt := bytes.Clone(frame)
		corrupt[position] ^= 0xff
		if _, err := aws.ReadMessage(bytes.NewReader(corrupt)); err == nil {
			t.Fatalf("flipping byte %d went unnoticed", position)
		}
	}
}

func FuzzReadMessage(f *testing.F) {
	f.Add(awstest.Event("messageStart", `{"role":"assistant"}`))
	f.Add(awstest.Frame(nil))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = aws.ReadMessage(bytes.NewReader(data))
	})
}
