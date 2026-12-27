package client

import (
	"bytes"
	"encoding/json"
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
)

// multipartForm builds a multipart/form-data body in memory. The first error is
// kept and returned by finish.
type multipartForm struct {
	buffer bytes.Buffer
	writer *multipart.Writer
	err    error
}

func newMultipartForm() *multipartForm {
	form := &multipartForm{}
	form.writer = multipart.NewWriter(&form.buffer)
	return form
}

// field adds a text field unless its value is blank.
func (f *multipartForm) field(name string, value string) {
	if f.err == nil && strings.TrimSpace(value) != "" {
		f.err = f.writer.WriteField(name, value)
	}
}

// jsonField adds value as JSON unless it is empty.
func (f *multipartForm) jsonField(name string, value any) {
	payload, err := json.Marshal(value)
	if err != nil && f.err == nil {
		f.err = fmt.Errorf("encode %s: %w", name, err)
	}
	if text := string(payload); text != "null" && text != "{}" {
		f.field(name, text)
	}
}

// file adds a file. A missing content type is detected from the data.
func (f *multipartForm) file(name string, filename string, contentType string, data []byte) {
	if strings.TrimSpace(contentType) == "" {
		contentType = http.DetectContentType(data)
	}
	f.fileHeader(name, filename, contentType)
	if f.err == nil {
		_, f.err = f.buffer.Write(data)
	}
}

// fileHeader starts a file part. The name and type come from the caller, so they
// are encoded in a way that cannot add or change headers.
func (f *multipartForm) fileHeader(name string, filename string, contentType string) {
	mediaType, err := sdkFileMediaType(contentType)
	if f.err == nil {
		f.err = err
	}
	if f.err != nil {
		return
	}
	_, f.err = f.writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {multipart.FileContentDisposition(name, sdkFileName(filename))},
		"Content-Type":        {mediaType},
	})
}

// finish returns the encoded body.
func (f *multipartForm) finish() ([]byte, error) {
	if f.err == nil {
		f.err = f.writer.Close()
	}
	if f.err != nil {
		return nil, fmt.Errorf("encode multipart body: %w", f.err)
	}
	return f.buffer.Bytes(), nil
}

// uploadBody is a multipart request body that reads the caller's file while it
// is sent.
type uploadBody struct {
	io.Reader
	length      int64
	contentType string
	closeOnce   sync.Once
	closed      chan struct{}
}

func newUploadBody(req *FileReaderUploadRequest) (*uploadBody, error) {
	if req.Reader == nil {
		return nil, fmt.Errorf("file reader is required")
	}
	if req.Size <= 0 {
		return nil, fmt.Errorf("file size must be the exact positive byte length")
	}
	form := newMultipartForm()
	form.field("filename", req.Filename)
	form.field("mime_type", req.MimeType)
	form.field("purpose", req.Purpose)
	form.field("expires_at", req.ExpiresAt)
	form.jsonField("metadata", req.Metadata)
	form.fileHeader("file", req.Filename, firstNonEmpty(req.ContentType, req.MimeType, "application/octet-stream"))
	prefixLength := form.buffer.Len()
	envelope, err := form.finish()
	if err != nil {
		return nil, err
	}
	length := int64(len(envelope)) + req.Size
	if length < 0 {
		return nil, fmt.Errorf("file size is too large to encode")
	}
	return &uploadBody{
		Reader: io.MultiReader(
			bytes.NewReader(envelope[:prefixLength]),
			&exactReader{source: req.Reader, size: req.Size, remaining: req.Size},
			bytes.NewReader(envelope[prefixLength:]),
		),
		length:      length,
		contentType: form.writer.FormDataContentType(),
		closed:      make(chan struct{}),
	}, nil
}

// Read stops at Close, because the caller may use its file again from then on.
func (b *uploadBody) Read(p []byte) (int, error) {
	select {
	case <-b.closed:
		return 0, errors.New("upload body is closed")
	default:
		return b.Reader.Read(p)
	}
}

// Close marks the body as sent.
func (b *uploadBody) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return nil
}

// exactReader fails if the source does not have exactly the declared size.
type exactReader struct {
	source    io.Reader
	size      int64
	remaining int64
}

func (r *exactReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, r.checkEnd()
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.source.Read(p)
	r.remaining -= int64(n)
	switch {
	case !errors.Is(err, io.EOF):
		return n, err
	case r.remaining > 0:
		return n, fmt.Errorf("file body is shorter than declared size %d (read %d)", r.size, r.size-r.remaining)
	default:
		return n, nil
	}
}

func (r *exactReader) checkEnd() error {
	n, err := r.source.Read(make([]byte, 1))
	switch {
	case n > 0:
		return fmt.Errorf("file body is longer than declared size %d", r.size)
	case err == nil:
		return fmt.Errorf("file reader returned no progress after declared size %d", r.size)
	default:
		return err
	}
}

func sdkFileName(value string) string {
	value = strings.ToValidUTF8(strings.TrimSpace(value), "_")
	value = path.Base(strings.ReplaceAll(value, "\\", "/"))
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '_'
		}
		return r
	}, value)
	switch value = strings.TrimSpace(value); value {
	case "", ".", "..", "/":
		return "file"
	default:
		return value
	}
}

func sdkFileMediaType(value string) (string, error) {
	mediaType, params, err := mime.ParseMediaType(value)
	if err != nil || !strings.Contains(mediaType, "/") {
		return "", fmt.Errorf("invalid file content type %q", value)
	}
	encoded := mime.FormatMediaType(mediaType, params)
	if encoded == "" {
		return "", fmt.Errorf("invalid file content type %q", value)
	}
	return encoded, nil
}

// firstNonEmpty returns the first value that has more than whitespace in it.
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
