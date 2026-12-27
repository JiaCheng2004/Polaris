package multipartstream

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

func codeOf(err error) string {
	if failure, ok := errors.AsType[*apierror.APIError](err); ok {
		return failure.Code
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

// A source may return its last bytes with or without io.EOF, and few or many at a time.
func TestBoundedReader(t *testing.T) {
	broken := func(source io.Reader) io.Reader {
		return io.MultiReader(io.LimitReader(source, 3), iotest.ErrReader(errors.New("disk failed")))
	}
	for name, source := range map[string]func(io.Reader) io.Reader{
		"plain":                  func(source io.Reader) io.Reader { return source },
		"data and EOF":           iotest.DataErrReader,
		"one byte":               iotest.OneByteReader,
		"one byte, data and EOF": func(source io.Reader) io.Reader { return iotest.DataErrReader(iotest.OneByteReader(source)) },
	} {
		for _, test := range []struct {
			content         string
			expected, limit int64
			change          func(io.Reader) io.Reader
			want, code      string
		}{
			{content: "hello", expected: 5, limit: 5, want: "hello"},
			{content: "hello", expected: 5, limit: 6, want: "hello"},
			{content: "hello", expected: 0, limit: 5, want: "hello"},
			{content: "hello", expected: -1, limit: 6, want: "hello"},
			{content: "hello", expected: 6, limit: 6, want: "hello", code: "file_size_mismatch"},
			{content: "hello", expected: 4, limit: 6, want: "hell", code: "file_size_mismatch"},
			{content: "hello", expected: 0, limit: 4, want: "hell", code: "file_too_large"},
			{content: "", expected: 0, limit: 4, code: "file_size_mismatch"},
			{content: "", expected: 1, limit: 4, code: "file_size_mismatch"},
			{content: "hello", expected: 5, limit: 5, change: broken, want: "hel", code: "disk failed"},
			{content: "hello", expected: 3, limit: 5, change: broken, want: "hel", code: "disk failed"},
		} {
			input := source(strings.NewReader(test.content))
			if test.change != nil {
				input = source(test.change(input))
			}
			stream := NewBoundedReader(t.Context(), input, test.expected, test.limit)
			content, err := io.ReadAll(stream)
			if string(content) != test.want || (err != nil) != (test.code != "") {
				t.Errorf("%s, %+v: %q, %v", name, test, content, err)
			}
			if n, again := stream.Read(make([]byte, 1)); n != 0 || again == nil || err != nil && again != err {
				t.Errorf("%s, %+v: another read = %d, %v", name, test, n, again)
			}
			if got := codeOf(stream.Finalize()); got != test.code {
				t.Errorf("%s, %+v: Finalize = %q", name, test, got)
			}
			if got := codeOf(stream.TerminalError()); got != test.code {
				t.Errorf("%s, %+v: TerminalError = %q", name, test, got)
			}
		}
	}
}

// A transport that knows the length need not ask for more bytes than that.
func TestFinalizeBeforeTheEnd(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, test := range map[string]struct {
		content                string
		expected, limit, taken int64
		code, terminal         string
		cancelled              bool
	}{
		"complete":            {content: "hello", expected: 5, limit: 5, taken: 5},
		"longer":              {content: "hello!", expected: 5, limit: 6, taken: 5, code: "file_size_mismatch"},
		"shorter":             {content: "hell", expected: 5, limit: 6, taken: 4, code: "provider_upload_incomplete"},
		"stopped early":       {content: "hello", expected: 5, limit: 5, taken: 2, code: "provider_upload_incomplete"},
		"never read":          {content: "hello", expected: 5, limit: 5, code: "provider_upload_incomplete"},
		"of unknown length":   {content: "hello", limit: 5, taken: 5, code: "provider_upload_incomplete"},
		"of a cancelled call": {content: "hello", expected: 5, limit: 5, code: "context canceled", cancelled: true},
	} {
		ctx := t.Context()
		if test.cancelled {
			ctx = cancelled
		}
		stream := NewBoundedReader(ctx, strings.NewReader(test.content), test.expected, test.limit)
		if _, err := io.CopyN(io.Discard, stream, test.taken); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := codeOf(stream.TerminalError()); got != test.terminal {
			t.Errorf("%s: TerminalError = %q", name, got)
		}
		if got := codeOf(stream.Finalize()); got != test.code {
			t.Errorf("%s: Finalize = %q, want %q", name, got, test.code)
		}
	}

	// Here the source says with its last bytes that there are no more.
	for content, code := range map[string]string{"hello": "", "hell": "file_size_mismatch"} {
		stream := NewBoundedReader(t.Context(), iotest.DataErrReader(strings.NewReader(content)), 5, 5)
		if _, err := io.CopyN(io.Discard, stream, int64(len(content))); err != nil {
			t.Fatal(err)
		}
		if err := stream.TerminalError(); err != nil {
			t.Errorf("%s: TerminalError = %v", content, err)
		}
		if got := codeOf(stream.Finalize()); got != code {
			t.Errorf("%s: Finalize = %q, want %q", content, got, code)
		}
	}
}
