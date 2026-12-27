package transport

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

// readFrames returns all frames and the error after the last one.
func readFrames(reader *SSEReader) ([]SSEFrame, error) {
	var frames []SSEFrame
	for {
		frame, err := reader.Next()
		if err != nil {
			return frames, err
		}
		frames = append(frames, frame)
	}
}

func TestSSEReader(t *testing.T) {
	long := strings.Repeat("0123456789abcde ", 1<<10)[:16<<10-1]
	for name, test := range map[string]struct {
		body string
		want []SSEFrame
	}{
		"empty":                  {"", nil},
		"only empty lines":       {"\n\r\n\n", nil},
		"data":                   {"data: {\"a\":1}\n\ndata: [DONE]\n\n", []SSEFrame{{Data: `{"a":1}`}, {Data: "[DONE]"}}},
		"named events":           {"event: start\ndata: {}\n\nevent:stop\ndata:{\"a\":\"b: c\"}\n\n", []SSEFrame{{"start", "{}"}, {"stop", `{"a":"b: c"}`}}},
		"name after the data":    {"data: {}\nevent: late\n\ndata: 1\n\n", []SSEFrame{{"late", "{}"}, {"", "1"}}},
		"windows line ends":      {"event: x\r\ndata: 1\r\n\r\ndata: 2\r\n\r\n", []SSEFrame{{"x", "1"}, {"", "2"}}},
		"several lines":          {"data: line1\ndata:\ndata: line2\n\n", []SSEFrame{{Data: "line1\n\nline2"}}},
		"events without data":    {"event: ping\n\nid: 7\nretry: 100\n\ndata:\n\ndata\n\n: keep-alive\n\ndata: {}\n\nevent: cut off", []SSEFrame{{}, {}, {Data: "{}"}}},
		"other fields":           {"database: x\ndat: y\n data: z\ndata: 1\n\n", []SSEFrame{{Data: "1"}}},
		"no empty line at last":  {"data: 1\n\ndata: 2\n", []SSEFrame{{Data: "1"}, {Data: "2"}}},
		"no line end at last":    {"data: 1\n\n: x\ndata: 2", []SSEFrame{{Data: "1"}, {Data: "2"}}},
		"half a line end":        {"data: 1\r\n\r", []SSEFrame{{Data: "1"}}},
		"longer than the buffer": {"data: " + long + "\n\ndata: 2\n\n", []SSEFrame{{Data: strings.TrimSpace(long)}, {Data: "2"}}},
		"ends with the buffer":   {"data: " + long[:16<<10-len("data: ")], []SSEFrame{{Data: strings.TrimSpace(long[:16<<10-len("data: ")])}}},
	} {
		for source, reader := range map[string]io.Reader{
			"whole": strings.NewReader(test.body), "bytes": iotest.OneByteReader(strings.NewReader(test.body)), "early end": iotest.DataErrReader(strings.NewReader(test.body)),
		} {
			if got, err := readFrames(NewSSEReader(reader)); err != io.EOF || !slices.Equal(got, test.want) {
				t.Errorf("%s (%s): %.200q, %v, want %.200q", name, source, got, err, test.want)
			}
		}
	}
}

func TestSSEReaderReportsABrokenStream(t *testing.T) {
	broken := errors.New("connection reset")
	for _, body := range []string{"data: 1\n\ndata: 2\n", "data: 1\n\ndata: 2", "data: 1\n\n"} {
		got, err := readFrames(NewSSEReader(io.MultiReader(strings.NewReader(body), iotest.ErrReader(broken))))
		if !errors.Is(err, broken) || !slices.Equal(got, []SSEFrame{{Data: "1"}}) {
			t.Errorf("%q: %q, %v", body, got, err)
		}
	}
}

// The limit holds for each event, with everything that the provider sends in it.
func TestSSEReaderLimitsEvents(t *testing.T) {
	const limit = 20_000
	fits := map[string]string{
		"one line":      "data: " + strings.Repeat("x", limit-len("data: ")),
		"several lines": strings.Repeat("data: 9999\n", limit/10),
		"comments":      strings.Repeat(":123456789\r\n", limit/10-1) + "data: 1234",
		"unknown field": strings.Repeat("y", limit-len("data: 1")) + "\ndata: 1",
	}
	for name, event := range fits {
		for _, end := range []string{"\n\n", ""} {
			if got, err := readFrames(NewSSEReaderWithLimit(strings.NewReader("data: 0\n\n"+event+end), limit)); err != io.EOF || len(got) != 2 {
				t.Errorf("%s: %d frames, %v", name, len(got), err)
			}
			if got, err := readFrames(NewSSEReaderWithLimit(strings.NewReader("data: 0\n\n"+event+"z"+end), limit)); !errors.Is(err, ErrSSEEventTooLarge) || len(got) != 1 {
				t.Errorf("%s with one byte more: %d frames, %v", name, len(got), err)
			}
		}
	}
	endless := NewSSEReaderWithLimit(neverEnding{}, limit)
	if _, err := endless.Next(); !errors.Is(err, ErrSSEEventTooLarge) {
		t.Errorf("a line without an end gives %v", err)
	}
	for _, unset := range []int{0, -1} {
		if got := NewSSEReaderWithLimit(strings.NewReader(""), unset).maxBytes; got != DefaultMaxSSEEventBytes {
			t.Errorf("a limit of %d became %d", unset, got)
		}
	}
}

type neverEnding struct{}

func (neverEnding) Read(p []byte) (int, error) {
	for index := range p {
		p[index] = 'x'
	}
	return len(p), nil
}

func FuzzSSEReader(f *testing.F) {
	f.Add("data: {\"a\":1}\n\ndata: [DONE]\n\n")
	f.Add("event: x\ndata: y\n\n")
	f.Add(": comment\r\ndata: partial")
	f.Add("")
	f.Fuzz(func(t *testing.T, body string) {
		whole, err := readFrames(NewSSEReader(strings.NewReader(body)))
		if err != io.EOF {
			t.Fatal(err)
		}
		if parts, err := readFrames(NewSSEReader(iotest.HalfReader(strings.NewReader(body)))); err != io.EOF || !slices.Equal(parts, whole) {
			t.Fatalf("read at once %q, in parts %q, %v", whole, parts, err)
		}
	})
}
