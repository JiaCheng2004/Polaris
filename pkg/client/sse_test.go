package client

import (
	"bufio"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func readAllSSEData(t *testing.T, wire io.Reader) []string {
	t.Helper()
	reader := bufio.NewReader(wire)
	var events []string
	for {
		data, err := readSSEData(reader)
		if err == io.EOF {
			return events
		}
		if err != nil {
			t.Fatalf("readSSEData() error = %v", err)
		}
		events = append(events, string(data))
	}
}

func TestReadSSEData(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		wire string
		want []string
	}{
		"empty":                {"", nil},
		"only comments":        {": keep-alive\n\n: keep-alive\n\n", nil},
		"one event":            {"data: {\"a\":1}\n\n", []string{`{"a":1}`}},
		"no space":             {"data:{\"a\":1}\n\n", []string{`{"a":1}`}},
		"named event":          {"event: delta\nid: 7\nretry: 10\ndata: 1\n\n", []string{"1"}},
		"several data lines":   {"data: {\ndata:   \"a\": 1\ndata: }\n\n", []string{"{\n  \"a\": 1\n}"}},
		"empty data line":      {"data: 1\ndata:\ndata: 2\n\n", []string{"1\n\n2"}},
		"event without data":   {"event: ping\n\ndata: 1\n\n", []string{"1"}},
		"CRLF":                 {"event: a\r\ndata: 1\r\n\r\ndata: 2\r\n\r\n", []string{"1", "2"}},
		"comment inside event": {"data: 1\n: keep-alive\ndata: 2\n\n", []string{"1\n2"}},
		"multi-byte":           {"data: \"héllo 世界 🌍\"\n\n", []string{`"héllo 世界 🌍"`}},
		"no final blank line":  {"data: 1\n\ndata: 2", []string{"1", "2"}},
		"no final CRLF":        {"data: 1\r\n", []string{"1"}},
		"extra blank lines":    {"\n\n\ndata: 1\n\n\n\n", []string{"1"}},
	} {
		if got := readAllSSEData(t, strings.NewReader(test.wire)); !slices.Equal(got, test.want) {
			t.Errorf("%s: events = %q, want %q", name, got, test.want)
		}
		if got := readAllSSEData(t, iotest.OneByteReader(strings.NewReader(test.wire))); !slices.Equal(got, test.want) {
			t.Errorf("%s, one byte at a time: events = %q, want %q", name, got, test.want)
		}
	}
}

func TestReadSSEDataAtEverySplit(t *testing.T) {
	t.Parallel()
	const wire = ": ping\r\n\r\nevent: a\r\ndata: {\"text\":\r\ndata: \"世界🌍\"}\r\n\r\ndata: [DONE]\n\n"
	want := []string{"{\"text\":\n\"世界🌍\"}", "[DONE]"}
	for split := range len(wire) + 1 {
		parts := io.MultiReader(strings.NewReader(wire[:split]), strings.NewReader(wire[split:]))
		if got := readAllSSEData(t, parts); !slices.Equal(got, want) {
			t.Fatalf("split at %d: events = %q", split, got)
		}
	}
}

func TestReadSSEDataLimitsOneEventOnly(t *testing.T) {
	t.Parallel()
	line := "data: " + strings.Repeat("x", 1<<20) + "\n"
	reader := bufio.NewReader(strings.NewReader(strings.Repeat(line, 17)))
	if _, err := readSSEData(reader); !errors.Is(err, errSSEEventTooLarge) {
		t.Fatalf("one event of 17 MiB: error = %v", err)
	}
	if got := readAllSSEData(t, strings.NewReader(strings.Repeat(line+"\n", 17))); len(got) != 17 {
		t.Fatalf("17 events of 1 MiB: got %d", len(got))
	}
	comment := ": " + strings.Repeat("x", 1<<20) + "\n\n"
	if got := readAllSSEData(t, strings.NewReader(strings.Repeat(comment, 17)+line)); len(got) != 1 {
		t.Fatalf("one event after 17 comments of 1 MiB: got %d", len(got))
	}
}

// A protocol may end with [DONE] or with the response.
func TestTypedStreamsAcceptBothEndings(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		final string
		open  func(eventStream) interface {
			Next() bool
			Err() error
		}
	}{
		"responses": {`{"type":"response.completed"}`, func(events eventStream) interface {
			Next() bool
			Err() error
		} {
			return &ResponsesStream{eventStream: events}
		}},
		"messages": {`{"type":"message_stop"}`, func(events eventStream) interface {
			Next() bool
			Err() error
		} {
			return &MessagesStream{eventStream: events}
		}},
	} {
		for _, ending := range []string{"", "data: [DONE]\n\n", "data: [DONE]"} {
			wire := "event: new\ndata: {\"type\":\"some.future.event\",\"x\":1}\n\ndata: " + test.final + "\n\n" + ending
			stream := test.open(testEventStream(strings.NewReader(wire)))
			count := 0
			for stream.Next() {
				count++
			}
			if stream.Err() != nil || count != 2 {
				t.Errorf("%s with ending %q: %d events, err = %v", name, ending, count, stream.Err())
			}
		}
	}
}

func TestStreamReportsBrokenConnection(t *testing.T) {
	t.Parallel()
	broken := errors.New("connection reset")
	events := testEventStream(io.MultiReader(strings.NewReader(chunkFrameForGoTest("a", "null")), iotest.ErrReader(broken)))
	stream := newChatStream(events)
	if !stream.Next() || stream.Next() {
		t.Fatal("the stream did not deliver exactly one chunk")
	}
	var requestErr *RequestError
	if !errors.Is(stream.Err(), broken) || !errors.As(stream.Err(), &requestErr) || requestErr.RequestID != testRequestID {
		t.Fatalf("stream.Err() = %#v", stream.Err())
	}
	if stream.Next() || stream.Close() != nil {
		t.Fatal("a failed stream must stay closed")
	}
}

func TestStreamRejectsMalformedEvents(t *testing.T) {
	t.Parallel()
	for _, wire := range []string{"data: {\n\n", "data: hello\n\n", "data: []\n\n"} {
		stream := newChatStreamForTest(wire)
		if stream.Next() || stream.Err() == nil {
			t.Errorf("%q was accepted", wire)
		}
	}
	for _, wire := range []string{"data: {}\n\n", "data: {\"type\":\"\"}\n\n", "data: null\n\n"} {
		responses := &ResponsesStream{eventStream: testEventStream(strings.NewReader(wire))}
		messages := &MessagesStream{eventStream: testEventStream(strings.NewReader(wire))}
		if responses.Next() || responses.Err() == nil || messages.Next() || messages.Err() == nil {
			t.Errorf("%q was accepted without a type", wire)
		}
	}
}
