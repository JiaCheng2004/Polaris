// Package multipartstream builds bounded, single-use multipart upload bodies
// without buffering file content. The closing multipart boundary is emitted
// only after the complete source has passed its size and read-error checks.
package multipartstream

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

// HardMaxFileBytes is Polaris's absolute file-transfer ceiling. A request may
// supply a lower deployment limit, and an adapter may impose a lower
// provider-specific limit, but no provider upload may exceed this value.
const HardMaxFileBytes int64 = 1 << 30

const copyBufferBytes = 32 << 10

// Field is one small non-file form field.
type Field struct {
	Name  string
	Value string
}

// File describes the single streamed file part.
type File struct {
	FieldName string
	Filename  string
	MediaType string
	Body      io.Reader
	Size      int64 // Positive means exact; zero or negative means unknown.
	MaxBytes  int64
}

// Body is a single-use multipart request body. Call Wait after the HTTP
// request returns to surface source read, size, and integrity failures that
// occurred in the producer goroutine.
type Body struct {
	reader        *io.PipeReader
	contentType   string
	contentLength int64
	done          chan struct{}

	mu  sync.Mutex
	err error
}

// New constructs a streaming multipart body. Only the small MIME envelope is
// buffered; file bytes flow directly from file.Body to the HTTP transport.
func New(ctx context.Context, fields []Field, file File) (*Body, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if file.Body == nil {
		return nil, apierror.InvalidRequest("missing_file", "file", "File body is required.")
	}
	if file.Size < 0 {
		return nil, apierror.InvalidRequest("invalid_file_size", "file", "File size must not be negative.")
	}
	maxBytes := Limit(file.MaxBytes)
	if file.Size > maxBytes {
		return nil, normalizeError(&LimitError{MaxBytes: maxBytes})
	}

	prefix, suffix, contentType, err := envelope(fields, file)
	if err != nil {
		return nil, normalizeError(err)
	}
	contentLength := int64(-1)
	if file.Size > 0 {
		if int64(len(prefix)) > int64(^uint64(0)>>1)-file.Size-int64(len(suffix)) {
			return nil, apierror.InvalidRequest("invalid_file_size", "file", "File size is too large to encode.")
		}
		contentLength = int64(len(prefix)) + file.Size + int64(len(suffix))
	}

	reader, writer := io.Pipe()
	body := &Body{
		reader:        reader,
		contentType:   contentType,
		contentLength: contentLength,
		done:          make(chan struct{}),
	}
	go body.produce(ctx, writer, prefix, suffix, file.Body, file.Size, maxBytes)
	return body, nil
}

// Read implements io.Reader.
func (b *Body) Read(p []byte) (int, error) { return b.reader.Read(p) }

// Close aborts transport consumption. It intentionally does not close the
// source: ownership remains with the caller that supplied File.Body.
func (b *Body) Close() error { return b.reader.Close() }

// ContentType returns the multipart Content-Type including its boundary.
func (b *Body) ContentType() string { return b.contentType }

// ContentLength returns the exact encoded length when the source size is
// known, or -1 when the request must use chunked transfer encoding.
func (b *Body) ContentLength() int64 { return b.contentLength }

// Wait blocks until the producer exits and returns its source/validation
// error. HTTP clients close request bodies on every return path, which
// unblocks a producer waiting on the pipe when the network request fails.
func (b *Body) Wait() error {
	<-b.done
	b.mu.Lock()
	defer b.mu.Unlock()
	return normalizeError(b.err)
}

func (b *Body) produce(ctx context.Context, writer *io.PipeWriter, prefix, suffix []byte, source io.Reader, size, maxBytes int64) {
	defer close(b.done)
	finish := func(err error) {
		b.mu.Lock()
		b.err = err
		b.mu.Unlock()
		if err != nil {
			_ = writer.CloseWithError(err)
			return
		}
		_ = writer.Close()
	}

	if err := writeContext(ctx, writer, prefix); err != nil {
		finish(err)
		return
	}
	stream := NewBoundedReader(ctx, source, size, maxBytes)
	_, err := io.CopyBuffer(writer, stream, make([]byte, copyBufferBytes))
	if err == nil {
		err = stream.Finalize()
	}
	if err != nil {
		// Never write suffix here: without the terminating boundary, an upstream
		// cannot interpret a truncated or corrupt upload as a valid multipart form.
		finish(err)
		return
	}
	finish(writeContext(ctx, writer, suffix))
}

// envelope encodes everything around the content of file.
func envelope(fields []Field, file File) (prefix, suffix []byte, contentType string, err error) {
	var encoded bytes.Buffer
	writer := multipart.NewWriter(&encoded)
	if err := writeFields(writer, fields); err != nil {
		return nil, nil, "", err
	}
	if _, err := createFile(writer, file); err != nil {
		return nil, nil, "", err
	}
	prefixLength := encoded.Len()
	if err := writer.Close(); err != nil {
		return nil, nil, "", fmt.Errorf("close multipart envelope: %w", err)
	}
	return encoded.Bytes()[:prefixLength], encoded.Bytes()[prefixLength:], writer.FormDataContentType(), nil
}

// Buffer encodes a form whose files are already in memory.
func Buffer(fields []Field, files ...File) (body []byte, contentType string, err error) {
	var encoded bytes.Buffer
	writer := multipart.NewWriter(&encoded)
	if err := writeFields(writer, fields); err != nil {
		return nil, "", err
	}
	for _, file := range files {
		part, err := createFile(writer, file)
		if err != nil {
			return nil, "", err
		}
		if _, err := io.Copy(part, file.Body); err != nil {
			return nil, "", fmt.Errorf("write multipart file %q: %w", file.FieldName, err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", fmt.Errorf("close multipart form: %w", err)
	}
	return encoded.Bytes(), writer.FormDataContentType(), nil
}

// writeFields leaves out the fields that have no value.
func writeFields(writer *multipart.Writer, fields []Field) error {
	for _, field := range fields {
		if strings.TrimSpace(field.Value) == "" {
			continue
		}
		if err := writer.WriteField(field.Name, field.Value); err != nil {
			return fmt.Errorf("write multipart field %q: %w", field.Name, err)
		}
	}
	return nil
}

func createFile(writer *multipart.Writer, file File) (io.Writer, error) {
	mediaType, err := MediaType(file.MediaType)
	if err != nil {
		return nil, err
	}
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {multipart.FileContentDisposition(cmp.Or(file.FieldName, "file"), Filename(file.Filename))},
		"Content-Type":        {mediaType},
	})
	if err != nil {
		return nil, fmt.Errorf("create multipart file part: %w", err)
	}
	return part, nil
}

// Filename removes path components and control characters from an
// untrusted filename before it is sent to a provider.
func Filename(value string) string {
	value = strings.ToValidUTF8(strings.TrimSpace(value), "_")
	value = path.Base(strings.ReplaceAll(value, "\\", "/"))
	value = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '_'
		}
		return r
	}, value))
	switch value {
	case "", ".", "..", "/":
		return "file"
	}
	for len(value) > 255 {
		_, width := utf8.DecodeLastRuneInString(value)
		value = value[:len(value)-width]
	}
	return value
}

// MediaType validates and canonicalizes a file media type for use in an HTTP
// header. An empty value becomes application/octet-stream.
func MediaType(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "application/octet-stream", nil
	}
	mediaType, params, err := mime.ParseMediaType(value)
	if err != nil || !strings.Contains(mediaType, "/") {
		return "", apierror.InvalidRequest("invalid_file_media_type", "file", "File media type is invalid.")
	}
	encoded := mime.FormatMediaType(strings.ToLower(mediaType), params)
	if encoded == "" {
		return "", apierror.InvalidRequest("invalid_file_media_type", "file", "File media type is invalid.")
	}
	return encoded, nil
}

func writeContext(ctx context.Context, writer io.Writer, payload []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := writer.Write(payload)
	return err
}

// Limit returns the lowest of the limits, of which zero or less means none, and of
// the ceiling of Polaris.
func Limit(limits ...int64) int64 {
	result := HardMaxFileBytes
	for _, limit := range limits {
		if limit > 0 && limit < result {
			result = limit
		}
	}
	return result
}

// LimitError indicates that a source exceeded its allowed bytes.
type LimitError struct{ MaxBytes int64 }

func (e *LimitError) Error() string { return fmt.Sprintf("file exceeds %d bytes", e.MaxBytes) }

// SizeError indicates that a declared positive size did not match the source.
type SizeError struct {
	Expected int64
	Actual   int64
}

func (e *SizeError) Error() string {
	return fmt.Sprintf("file size mismatch: expected %d bytes, received %d", e.Expected, e.Actual)
}

// IncompleteError indicates that an upstream responded before consuming the
// complete request body.
type IncompleteError struct{}

func (*IncompleteError) Error() string { return "provider did not consume the complete file upload" }

func normalizeError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*apierror.APIError](err); ok {
		return err
	}
	if limitErr, ok := errors.AsType[*LimitError](err); ok {
		return apierror.NewError(
			http.StatusRequestEntityTooLarge,
			"invalid_request_error",
			"file_too_large",
			"file",
			fmt.Sprintf("File exceeds the maximum size of %d bytes.", limitErr.MaxBytes),
		)
	}
	if _, ok := errors.AsType[*SizeError](err); ok {
		return apierror.InvalidRequest("file_size_mismatch", "file", "File body does not match its declared size.")
	}
	if _, ok := errors.AsType[*IncompleteError](err); ok {
		return apierror.NewError(http.StatusBadGateway, "provider_error", "provider_upload_incomplete", "file", "Provider accepted a response before consuming the complete file upload.")
	}
	return err
}
