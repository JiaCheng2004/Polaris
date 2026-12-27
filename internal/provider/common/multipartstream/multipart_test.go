package multipartstream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

func TestMultipartStreamsWithoutPreReadingAndSetsKnownLength(t *testing.T) {
	source := &countingReader{reader: strings.NewReader(strings.Repeat("x", 2<<20))}
	body, err := New(context.Background(), []Field{{Name: "purpose", Value: "user_data"}}, File{
		FieldName: "file", Filename: "report.pdf", MediaType: "application/pdf",
		Body: source, Size: 2 << 20, MaxBytes: 3 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if source.read != 0 {
		t.Fatalf("source was read during construction: %d bytes", source.read)
	}
	payload, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := body.Wait(); err != nil {
		t.Fatal(err)
	}
	if int64(len(payload)) != body.ContentLength() {
		t.Fatalf("encoded bytes = %d, Content-Length = %d", len(payload), body.ContentLength())
	}
	mediaType, params, err := mime.ParseMediaType(body.ContentType())
	if err != nil || mediaType != "multipart/form-data" {
		t.Fatalf("content type = %q, err = %v", body.ContentType(), err)
	}
	reader := multipart.NewReader(bytes.NewReader(payload), params["boundary"])
	fields := map[string][]byte{}
	for {
		part, partErr := reader.NextPart()
		if errors.Is(partErr, io.EOF) {
			break
		}
		if partErr != nil {
			t.Fatal(partErr)
		}
		fields[part.FormName()], partErr = io.ReadAll(part)
		if partErr != nil {
			t.Fatal(partErr)
		}
	}
	if string(fields["purpose"]) != "user_data" || len(fields["file"]) != 2<<20 {
		t.Fatalf("multipart fields are incomplete: purpose=%q file=%d", fields["purpose"], len(fields["file"]))
	}
}

func TestMultipartRejectsShortLongAndUnknownOversizedBodiesWithoutTerminator(t *testing.T) {
	tests := []struct {
		name string
		body string
		size int64
		max  int64
		code string
	}{
		{name: "short", body: "abc", size: 4, max: 10, code: "file_size_mismatch"},
		{name: "long", body: "abcde", size: 4, max: 10, code: "file_size_mismatch"},
		{name: "unknown oversized", body: "abcdef", size: 0, max: 5, code: "file_too_large"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stream, err := New(context.Background(), nil, File{Body: strings.NewReader(test.body), Size: test.size, MaxBytes: test.max})
			if err != nil {
				t.Fatal(err)
			}
			payload, readErr := io.ReadAll(stream)
			waitErr := stream.Wait()
			var apiErr *apierror.APIError
			if !errors.As(waitErr, &apiErr) || apiErr.Code != test.code || readErr == nil {
				t.Fatalf("read error = %v, wait error = %#v", readErr, waitErr)
			}
			_, params, _ := mime.ParseMediaType(stream.ContentType())
			if bytes.Contains(payload, []byte("--"+params["boundary"]+"--")) {
				t.Fatal("invalid upload contained a terminating multipart boundary")
			}
		})
	}
}

func TestMultipartSanitizesFilenameAndRejectsMediaTypeInjection(t *testing.T) {
	body, err := New(context.Background(), nil, File{
		Body: strings.NewReader("x"), Size: 1,
		Filename: "../../safe.pdf\r\nX-Evil: injected", MediaType: "application/pdf",
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := body.Wait(); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(payload, []byte("\r\nX-Evil:")) || bytes.Contains(payload, []byte("../")) {
		t.Fatalf("unsafe multipart header: %q", payload[:min(len(payload), 300)])
	}
	if _, err := New(context.Background(), nil, File{
		Body: strings.NewReader("x"), Size: 1, MediaType: "application/pdf\r\nX-Evil: yes",
	}); err == nil {
		t.Fatal("media type injection was accepted")
	}
}

// RFC 7578 forbids the encoding of file names that other headers have (filename*=).
func TestFileNamesAreWrittenInUTF8(t *testing.T) {
	for name, want := range map[string]string{
		"a.wav":     `form-data; name="file"; filename="a.wav"`,
		"Übung.pdf": `form-data; name="file"; filename="Übung.pdf"`,
		`a"b\c.txt`: `form-data; name="file"; filename="c.txt"`,
		`a"b.txt`:   `form-data; name="file"; filename="a\"b.txt"`,
	} {
		content, _, err := Buffer(nil, File{Filename: name, Body: strings.NewReader("x")})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(content, []byte("Content-Disposition: "+want+"\r\n")) {
			t.Errorf("%s is written as %q", name, content)
		}
	}
}

func TestFilename(t *testing.T) {
	for name, want := range map[string]string{
		"report.pdf": "report.pdf", "../../etc/passwd": "passwd", `C:\Users\me\a.pdf`: "a.pdf", "a\x00b\r\nc\x7f": "a_b__c_",
		"": "file", " ": "file", ".": "file", "..": "file", "/": "file", "a/..": "file", "a/ ": "a", "a/ /": "file", "bad\xffbyte": "bad_byte",
		strings.Repeat("é", 200): strings.Repeat("é", 127), strings.Repeat("a", 255): strings.Repeat("a", 255),
	} {
		if got := Filename(name); got != want {
			t.Errorf("Filename(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestMediaType(t *testing.T) {
	for name, want := range map[string]string{
		"": "application/octet-stream", " Text/Plain; charset=UTF-8 ": "text/plain; charset=UTF-8",
		"pdf": "", "application/pdf\r\nX-Evil: yes": "", "a/b; =": "",
	} {
		got, err := MediaType(name)
		if got != want || (codeOf(err) == "invalid_file_media_type") != (want == "") {
			t.Errorf("MediaType(%q) = %q, %v, want %q", name, got, err, want)
		}
	}
}

func TestLimit(t *testing.T) {
	for want, limits := range map[int64][]int64{HardMaxFileBytes: {0, -1, HardMaxFileBytes + 1}, 5: {0, 7, 5, 6}} {
		if got := Limit(limits...); got != want {
			t.Errorf("Limit(%v) = %d, want %d", limits, got, want)
		}
	}
}

// Nothing can be sent for these files, so nobody may begin to.
func TestFilesThatCannotBeSent(t *testing.T) {
	for code, file := range map[string]File{
		"missing_file":            {Size: 1},
		"invalid_file_size":       {Body: strings.NewReader("x"), Size: -1},
		"file_too_large":          {Body: strings.NewReader("x"), Size: 11, MaxBytes: 10},
		"invalid_file_media_type": {Body: strings.NewReader("x"), Size: 1, MediaType: "pdf"},
	} {
		if body, err := New(t.Context(), nil, file); body != nil || codeOf(err) != code {
			t.Errorf("%s: %v", code, err)
		}
	}
}

func TestMultipartPreservesSourceReadError(t *testing.T) {
	want := errors.New("immutable source failed")
	body, err := New(context.Background(), nil, File{Body: io.MultiReader(strings.NewReader("ok"), errorReader{err: want}), Size: 4, MaxBytes: 10})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, body)
	if err := body.Wait(); !errors.Is(err, want) {
		t.Fatalf("Wait() error = %v, want source error", err)
	}
}

func TestMultipartCancellationStopsBeforeTerminator(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	body, err := New(ctx, nil, File{Body: strings.NewReader("payload"), Size: 7, MaxBytes: 10})
	if err != nil {
		t.Fatal(err)
	}
	payload, readErr := io.ReadAll(body)
	if !errors.Is(body.Wait(), context.Canceled) || !errors.Is(readErr, context.Canceled) {
		t.Fatalf("read error = %v, want context cancellation", readErr)
	}
	_, params, _ := mime.ParseMediaType(body.ContentType())
	if bytes.Contains(payload, []byte("--"+params["boundary"]+"--")) {
		t.Fatal("cancelled upload contained a terminating boundary")
	}
}

type countingReader struct {
	reader io.Reader
	read   int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.read += int64(n)
	return n, err
}

type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }
