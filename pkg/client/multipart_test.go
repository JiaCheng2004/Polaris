package client

import (
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
)

// fileParts returns the file parts of a multipart request.
func fileParts(t *testing.T, r *http.Request) []*multipart.Part {
	t.Helper()
	reader, err := r.MultipartReader()
	if err != nil {
		t.Errorf("MultipartReader() error = %v", err)
		return nil
	}
	var parts []*multipart.Part
	for {
		part, err := reader.NextPart()
		if err != nil {
			return parts
		}
		_, _ = io.Copy(io.Discard, part)
		if part.FileName() != "" {
			parts = append(parts, part)
		}
	}
}

func TestFileNamesCannotChangePartHeaders(t *testing.T) {
	t.Parallel()
	var parts []*multipart.Part
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		parts = fileParts(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	})
	client := newTestClient(t, server.URL)
	ctx := context.Background()
	for _, sender := range []struct {
		name, fallback string
		send           func(filename string) error
	}{
		{"image", "image.png", func(filename string) error {
			_, err := client.EditImage(ctx, &ImageEditRequest{Image: []byte("x"), ImageFilename: filename})
			return err
		}},
		{"recording", "file", func(filename string) error { // the gateway recognizes recordings without an extension
			_, err := client.CreateTranscription(ctx, &TranscriptionRequest{File: []byte("x"), Filename: filename})
			return err
		}},
		{"file", "file", func(filename string) error {
			_, err := client.UploadFile(ctx, &FileUploadRequest{File: []byte("x"), Filename: filename})
			return err
		}},
	} {
		name, fallback := sender.name, sender.fallback
		for filename, want := range map[string]string{
			"":                       fallback,
			" ":                      fallback,
			"photo.png":              "photo.png",
			"図 1.png":                "図 1.png",
			`C:\dir\photo.png`:       "photo.png",
			"/etc/../passwd":         "passwd",
			"..":                     "file",
			"bad\xffbyte":            "bad_byte",
			`a.png"; name="model`:    `a.png"; name="model`,
			"a\"\r\nX-Injected: 1\r": `a"__X-Injected: 1`,
			"a\x00\u0085b":           "a__b",
		} {
			if err := sender.send(filename); err != nil || len(parts) != 1 {
				t.Errorf("%s, %q: %d files, error = %v", name, filename, len(parts), err)
				continue
			}
			if got := parts[0].FileName(); got != want || len(parts[0].Header) != 2 {
				t.Errorf("%s, %q: file name = %q, want %q, headers = %v", name, filename, got, want, parts[0].Header)
			}
			// RFC 7578 forbids the encoding of names that other headers have.
			if strings.Contains(parts[0].Header.Get("Content-Disposition"), "filename*") {
				t.Errorf("%s, %q: headers = %v", name, filename, parts[0].Header)
			}
		}
	}
}

// The gateway also looks at the file's name, so it knows more types than the client.
func TestUnknownFileTypeIsLeftToTheGateway(t *testing.T) {
	t.Parallel()
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := fileParts(t, r)[0].Header.Get("Content-Type"); got != "application/octet-stream" {
			t.Errorf("Content-Type = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	})
	client := newTestClient(t, server.URL)
	if _, err := client.UploadFile(t.Context(), &FileUploadRequest{File: []byte("a,b\n1,2\n"), Filename: "table.csv"}); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidFileTypesAreRejected(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, "http://127.0.0.1:1")
	for _, contentType := range []string{"image/png\r\nX-Injected: 1", "png", "image/", "image/png; ="} {
		_, err := client.EditImage(context.Background(), &ImageEditRequest{Image: []byte("x"), ImageContentType: contentType})
		if err == nil || !strings.Contains(err.Error(), "invalid file content type") {
			t.Errorf("%q: error = %v", contentType, err)
		}
	}
}

func TestUploadBodyRejectsImpossibleSizes(t *testing.T) {
	t.Parallel()
	for name, request := range map[string]*FileReaderUploadRequest{
		"no reader": {Size: 1},
		"zero":      {Reader: strings.NewReader("")},
		"negative":  {Reader: strings.NewReader(""), Size: -1},
		"overflow":  {Reader: strings.NewReader(""), Size: 1<<63 - 1},
	} {
		if _, err := newUploadBody(request); err == nil {
			t.Errorf("%s: size was accepted", name)
		}
	}
}
