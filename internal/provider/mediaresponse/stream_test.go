package mediaresponse

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

func TestPrepareVideoStreamDoesNotBufferAsset(t *testing.T) {
	payload := make([]byte, 2<<20)
	copy(payload, []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'})
	body := &trackedResponseBody{reader: bytes.NewReader(payload)}
	stream, err := PrepareVideoStream(&http.Response{
		Body:          body,
		ContentLength: int64(len(payload)),
		Header:        http.Header{"Content-Type": []string{"video/mp4"}},
	}, int64(len(payload)), "TestProvider", "video/mp4")
	if err != nil {
		t.Fatalf("PrepareVideoStream() error = %v", err)
	}
	if body.readBytes > videoSniffBytes+1 {
		t.Fatalf("prepare read %d bytes, want at most %d", body.readBytes, videoSniffBytes+1)
	}
	if body.readBytes >= int64(len(payload)) {
		t.Fatal("PrepareVideoStream buffered the complete asset")
	}
	got, err := io.ReadAll(stream.Body)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("streamed payload differs from source")
	}
	if err := stream.Body.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if body.closeCount != 1 {
		t.Fatalf("underlying close count = %d, want 1", body.closeCount)
	}
}

func TestPrepareVideoStreamRejectsBeforeOwnershipTransfer(t *testing.T) {
	tests := []struct {
		name          string
		payload       []byte
		contentLength int64
		maxBytes      int64
		contentType   string
		failure       error // after the payload
		wantCode      string
	}{
		{name: "declared too large", payload: validMP4Prefix(), contentLength: 9, maxBytes: 8, contentType: "video/mp4", wantCode: "provider_response_too_large"},
		{name: "unknown too large", payload: []byte{0, 0, 0, 0, 1}, contentLength: -1, maxBytes: 4, contentType: "video/mp4", wantCode: "provider_response_too_large"},
		{name: "empty", payload: nil, contentLength: -1, maxBytes: 8, contentType: "video/mp4", wantCode: "provider_invalid_response"},
		{name: "truncated declaration", payload: validMP4Prefix(), contentLength: 128, maxBytes: 256, contentType: "video/mp4", wantCode: "provider_invalid_response"},
		{name: "empty declaration", payload: nil, contentLength: 0, maxBytes: 8, contentType: "video/mp4", wantCode: "provider_invalid_response"},
		{name: "invalid type", payload: validMP4Prefix(), contentLength: -1, maxBytes: 256, contentType: "video", wantCode: "provider_media_type_invalid"},
		{name: "html masquerading as video", payload: []byte("<!doctype html><title>error</title>"), contentLength: -1, maxBytes: 256, contentType: "video/mp4", wantCode: "provider_media_type_invalid"},
		{name: "invalid declared type", payload: validMP4Prefix(), contentLength: -1, maxBytes: 256, contentType: "application/json", wantCode: "provider_media_type_invalid"},
		{name: "broken off", payload: validMP4Prefix(), contentLength: -1, maxBytes: 256, contentType: "video/mp4", failure: io.ErrUnexpectedEOF, wantCode: "provider_invalid_response"},
		{name: "too slow", payload: validMP4Prefix(), contentLength: -1, maxBytes: 256, contentType: "video/mp4", failure: execution.ErrStreamIdleTimeout, wantCode: "provider_stream_idle_timeout"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			body := &trackedResponseBody{reader: bytes.NewReader(test.payload)}
			if test.failure != nil {
				body.reader = io.MultiReader(body.reader, iotest.ErrReader(test.failure))
			}
			_, err := PrepareVideoStream(&http.Response{
				Body:          body,
				ContentLength: test.contentLength,
				Header:        http.Header{"Content-Type": []string{test.contentType}},
			}, test.maxBytes, "TestProvider", "video/mp4")
			var apiErr *apierror.APIError
			if !errors.As(err, &apiErr) || apiErr.Code != test.wantCode {
				t.Fatalf("error = %T %#v, want code %q", err, err, test.wantCode)
			}
			if body.marked == nil {
				t.Fatal("provider response failure was not marked")
			}
			if body.closeCount != 1 {
				t.Fatalf("underlying close count = %d, want 1", body.closeCount)
			}
		})
	}
}

func TestPrepareVideoStreamNamesTheMediaType(t *testing.T) {
	const webm = "\x1a\x45\xdf\xa3 webm"
	for _, test := range []struct{ declared, fallback, content, want string }{
		{"video/quicktime; codecs=x", "video/mp4", webm, "video/quicktime"},
		{"application/octet-stream", "video/mp4", webm, "video/webm"},
		{"binary/octet-stream", "video/mp4", "unknown \x00", "video/mp4"},
		{"", "video/mp4", webm, "video/webm"},
		{"", "", "unknown \x00", "application/octet-stream"},
	} {
		header := http.Header{}
		if test.declared != "" {
			header.Set("Content-Type", test.declared)
		}
		stream, err := PrepareVideoStream(&http.Response{
			Body: io.NopCloser(strings.NewReader(test.content)), ContentLength: -1, Header: header,
		}, 1<<20, "TestProvider", test.fallback)
		if err != nil || stream.ContentType != test.want {
			t.Errorf("declared %q, fallback %q: %+v, %v; want %s", test.declared, test.fallback, stream, err, test.want)
		}
	}
}

func TestVideoBody(t *testing.T) {
	const size = 3 * videoSniffBytes
	video := bytes.Repeat([]byte{0}, int(size))
	copy(video, validMP4Prefix())
	thenFails := func(err error) func(io.Reader) io.Reader {
		return func(body io.Reader) io.Reader { return io.MultiReader(body, iotest.ErrReader(err)) }
	}
	for name, test := range map[string]struct {
		content            []byte
		declared, maxBytes int64
		change             func(io.Reader) io.Reader
		want               []byte
		code               string
	}{
		"declared":                        {content: video, declared: size, maxBytes: size, want: video},
		"declared, more than that":        {content: append(video[:size:size], 1), declared: size, maxBytes: size + 1, want: video},
		"declared, less than that":        {content: video, declared: size + 1, maxBytes: size + 1, want: video, code: "provider_invalid_response"},
		"undeclared":                      {content: video, declared: -1, maxBytes: size + 1, want: video},
		"undeclared, of the largest size": {content: video, declared: -1, maxBytes: size, want: video},
		"undeclared, too large":           {content: video, declared: -1, maxBytes: size - 1, want: video[:size-1], code: "provider_response_too_large"},
		"short":                           {content: video[:20], declared: -1, maxBytes: size, want: video[:20]},
		"short and declared":              {content: video[:20], declared: 20, maxBytes: 20, want: video[:20]},
		"broken off":                      {content: video, declared: -1, maxBytes: size + 1, change: thenFails(io.ErrUnexpectedEOF), want: video, code: "provider_invalid_response"},
		"too slow":                        {content: video, declared: -1, maxBytes: size + 1, change: thenFails(execution.ErrStreamIdleTimeout), want: video, code: "provider_stream_idle_timeout"},
		"after the deadline":              {content: video, declared: -1, maxBytes: size + 1, change: thenFails(context.DeadlineExceeded), want: video, code: "provider_timeout"},
		"cancelled":                       {content: video, declared: -1, maxBytes: size + 1, change: thenFails(context.Canceled), want: video, code: "provider_transport_error"},
		"without progress": {content: video, declared: -1, maxBytes: size + 1, change: func(body io.Reader) io.Reader {
			return io.MultiReader(body, emptyReader{})
		}, want: video, code: "provider_invalid_response"},
	} {
		for style, source := range map[string]func(io.Reader) io.Reader{
			"": func(body io.Reader) io.Reader { return body }, ", with its end": iotest.DataErrReader, ", byte by byte": iotest.OneByteReader,
		} {
			if name == "without progress" && style == ", with its end" {
				continue // DataErrReader waits for the end itself
			}
			t.Run(name+style, func(t *testing.T) {
				content := io.Reader(bytes.NewReader(test.content))
				if test.change != nil {
					content = test.change(content)
				}
				body := &trackedResponseBody{reader: source(content)}
				stream, err := PrepareVideoStream(&http.Response{
					Body: body, ContentLength: test.declared, Header: http.Header{"Content-Type": {"video/mp4"}},
				}, test.maxBytes, "TestProvider", "")
				if err != nil {
					t.Fatal(err)
				}
				if want := int64(len(test.want)); stream.ContentLength >= 0 && test.code == "" && stream.ContentLength != want || stream.ContentLength < 0 && want == 20 {
					t.Errorf("ContentLength = %d", stream.ContentLength)
				}
				if n, err := stream.Body.Read(nil); n != 0 || err != nil {
					t.Errorf("Read(nil) = %d, %v", n, err)
				}
				got, err := io.ReadAll(iotest.HalfReader(stream.Body))
				if !bytes.Equal(got, test.want) || apierror.From(err).Code != test.code && test.code != "" || (err == nil) != (test.code == "") {
					t.Fatalf("read %d bytes, want %d; error = %v, want %q", len(got), len(test.want), err, test.code)
				}
				if body.marked != err {
					t.Errorf("the failure %v was reported as %v", err, body.marked)
				}
				again := cmp.Or(err, io.EOF)
				if n, err := stream.Body.Read(make([]byte, 1)); n != 0 || err != again {
					t.Errorf("another read = %d, %v, want %v", n, err, again)
				}
			})
		}
	}
}

// What the reader of a video notices is a failure of its provider, too.
func TestVideoBodyReportsForeignFailures(t *testing.T) {
	body := &trackedResponseBody{reader: bytes.NewReader(validMP4Prefix())}
	stream, err := PrepareVideoStream(&http.Response{Body: body, ContentLength: -1}, 1<<20, "TestProvider", "")
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("not a video after all")
	transport.MarkProviderResponseFailure(stream.Body, failure)
	if err := stream.Body.Close(); err != nil || body.closeCount != 1 || body.marked != failure {
		t.Errorf("body = %+v, %v", body, err)
	}
}

func validMP4Prefix() []byte {
	return []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 1}
}

type trackedResponseBody struct {
	reader     io.Reader
	readBytes  int64
	closeCount int
	marked     error
}

func (b *trackedResponseBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	b.readBytes += int64(n)
	return n, err
}

func (b *trackedResponseBody) Close() error {
	b.closeCount++
	return nil
}

func (b *trackedResponseBody) MarkProviderResponseFailure(err error) {
	b.marked = err
}

type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, nil }
