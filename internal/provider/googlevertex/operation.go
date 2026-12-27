package googlevertex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/googlerpc"
	"github.com/JiaCheng2004/Polaris/internal/tempfile"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	maxVideoBytes     = modality.MaxVideoAssetBytes
	maxOperationBytes = 1 << 20 // without the video
	jsonWhitespace    = " \t\r\n"
)

// operation is a google.longrunning.Operation that generates one video.
type operation struct {
	Name     string            `json:"name"`
	Done     bool              `json:"done"`
	Error    *googlerpc.Status `json:"error"`
	Response struct {
		FilteredCount   int      `json:"raiMediaFilteredCount"`
		FilteredReasons []string `json:"raiMediaFilteredReasons"`
		Videos          []struct {
			MediaType string `json:"mimeType"`
		} `json:"videos"`
	} `json:"response"`
}

func (o *operation) status() *modality.VideoStatus {
	status := &modality.VideoStatus{JobID: o.Name, Status: "failed"}
	switch {
	case !o.Done:
		status.Status = "processing"
	case o.Error != nil:
		reported := o.Error.Reported(providerName)
		status.Error = &modality.VideoError{Type: reported.Type, Code: reported.Code, Message: reported.Message}
	case len(o.Response.Videos) > 0:
		status.Status = "completed"
		status.Result = &modality.VideoResult{ContentType: o.mediaType()}
	case o.Response.FilteredCount > 0 || len(o.Response.FilteredReasons) > 0:
		message := "Google withheld the video because of its usage policies."
		if reasons := strings.Join(o.Response.FilteredReasons, " "); reasons != "" {
			message += " " + reasons
		}
		status.Error = &modality.VideoError{Type: "invalid_request_error", Code: "content_filter", Message: message}
	default:
		status.Error = &modality.VideoError{Type: "provider_error", Code: "video_generation_failed", Message: "Google Vertex finished the job without a video."}
	}
	return status
}

func (o *operation) mediaType() string {
	if len(o.Response.Videos) > 0 && o.Response.Videos[0].MediaType != "" {
		return o.Response.Videos[0].MediaType
	}
	return "video/mp4"
}

// fetchOperation reads the state of a job, and writes its video to video. A
// caller that wants only the state passes nil.
func (a *VideoAdapter) fetchOperation(ctx context.Context, jobID string, video io.Writer) (*operation, error) {
	resp, err := a.client.call(ctx, "fetchPredictOperation", "", a.model, map[string]string{"operationName": jobID}, transport.WithLongBody(), transport.WithRetryable())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, apierror.NewError(http.StatusNotFound, "invalid_request_error", "job_not_found", "id", "Video job was not found.")
	case resp.StatusCode >= http.StatusBadRequest:
		return nil, a.client.ResponseError(resp)
	}
	fetched, err := readOperation(resp.Body, video)
	if err == nil && fetched.Name != jobID {
		err = apierror.InvalidResponse("Google Vertex returned another operation than requested.")
	}
	var local *tempfile.Error
	if err != nil && !errors.As(err, &local) {
		transport.MarkProviderResponseFailure(resp.Body, err)
	}
	return fetched, err
}

// readOperation decodes an operation. Google embeds the finished video in it as
// one base64 string, which can be too large for memory, so the string is taken
// out of the document and decoded as it arrives.
func readOperation(body io.Reader, video io.Writer) (*operation, error) {
	reader := operationReader{source: bufio.NewReaderSize(body, 64<<10), maxVideoBytes: maxVideoBytes}
	for {
		// There are no quotation marks between strings, so the next one starts a
		// string.
		switch err := reader.readThroughQuote(); {
		case errors.Is(err, io.EOF):
			return decodeOperation(reader.document)
		case err != nil:
			return nil, err
		}
		if !reader.atVideo() {
			if err := reader.finishString(); err != nil {
				return nil, err
			}
			continue
		}
		if video == nil {
			// The state normally precedes the video. The rest of the answer, which
			// may be hundreds of megabytes, need not be transferred then.
			if fetched, err := decodeOperation(closeDocument(reader.document)); err == nil && fetched.Done && fetched.Name != "" {
				return fetched, nil
			}
			video = io.Discard
		}
		if err := reader.decodeVideo(video); err != nil {
			return nil, err
		}
		reader.document = append(reader.document, '"')
		video = io.Discard // one video was requested
	}
}

func decodeOperation(document []byte) (*operation, error) {
	decoded := new(operation)
	return decoded, transport.DecodeJSONResponse(bytes.NewReader(document), int64(len(document)), maxOperationBytes, decoded, providerName)
}

// closeDocument completes a document that ends within a string.
func closeDocument(document []byte) []byte {
	closed := append(slices.Clone(document), '"')
	decoder := json.NewDecoder(bytes.NewReader(closed))
	var open []byte
	for {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		switch token {
		case json.Delim('{'):
			open = append(open, '}')
		case json.Delim('['):
			open = append(open, ']')
		case json.Delim('}'), json.Delim(']'):
			open = open[:len(open)-1]
		}
	}
	slices.Reverse(open)
	return append(closed, open...)
}

type operationReader struct {
	source        *bufio.Reader
	maxVideoBytes int64
	document      []byte // what has been read, without the content of videos
}

// readThroughQuote continues the document up to and including the next
// quotation mark. It returns io.EOF when the answer ends before one.
func (r *operationReader) readThroughQuote() error {
	for {
		text, err := r.source.ReadSlice('"')
		r.document = append(r.document, text...)
		if len(r.document) > maxOperationBytes {
			return transport.ResponseTooLargeError(providerName, "video operation", maxOperationBytes)
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
		case err != nil && !errors.Is(err, io.EOF):
			return readError(err)
		default:
			return err
		}
	}
}

func (r *operationReader) finishString() error {
	for {
		if err := r.readThroughQuote(); err != nil {
			return readError(err)
		}
		text := r.document[:len(r.document)-1]
		escapes := len(text) - len(bytes.TrimRight(text, `\`))
		if escapes%2 == 0 {
			return nil
		}
	}
}

// atVideo reports whether the string that just began is the content of a video.
func (r *operationReader) atVideo() bool {
	text := bytes.TrimRight(r.document[:len(r.document)-1], jsonWhitespace)
	name, isValue := bytes.CutSuffix(text, []byte(":"))
	return isValue && bytes.HasSuffix(bytes.TrimRight(name, jsonWhitespace), []byte(`"bytesBase64Encoded"`))
}

func (r *operationReader) decodeVideo(video io.Writer) error {
	content := base64.NewDecoder(base64.StdEncoding, &base64String{source: r.source})
	size, err := io.CopyBuffer(video, io.LimitReader(content, r.maxVideoBytes+1), make([]byte, 64<<10))
	if err != nil {
		return readError(err)
	}
	if size > r.maxVideoBytes {
		return transport.ResponseTooLargeError(providerName, "video asset", r.maxVideoBytes)
	}
	return nil
}

// base64String reads the rest of a JSON string that contains base64.
type base64String struct {
	source *bufio.Reader
	ended  bool
}

func (s *base64String) Read(p []byte) (int, error) {
	if s.ended {
		return 0, io.EOF
	}
	if _, err := s.source.Peek(1); err != nil {
		return 0, unexpectedEOF(err)
	}
	plain, _ := s.source.Peek(min(s.source.Buffered(), len(p)))
	for _, special := range []byte(`"\`) {
		if end := bytes.IndexByte(plain, special); end >= 0 {
			plain = plain[:end]
		}
	}
	if n := copy(p, plain); n > 0 {
		return s.source.Discard(n)
	}
	char, err := s.source.ReadByte()
	if err == nil && char == '"' {
		s.ended = true
		return 0, io.EOF
	}
	if p[0], err = s.unescape(); err != nil {
		return 0, unexpectedEOF(err)
	}
	return 1, nil
}

func unexpectedEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// unescape supports the escapes that JSON encoders use for base64: slashes, line
// breaks, and the code points of characters that are special in HTML.
func (s *base64String) unescape() (byte, error) {
	switch char, err := s.source.ReadByte(); {
	case err != nil:
		return 0, err
	case char == '/':
		return '/', nil
	case char == 'n' || char == 'r':
		return '\n', nil
	case char == 'u':
		var code [4]byte
		if _, err := io.ReadFull(s.source, code[:]); err != nil {
			return 0, err
		}
		value, err := strconv.ParseUint(string(code[:]), 16, 7)
		if err != nil {
			return 0, errInvalidVideo
		}
		return byte(value), nil
	default:
		return 0, errInvalidVideo
	}
}

var errInvalidVideo = apierror.InvalidResponse("Google Vertex returned video content that is not valid base64.")

func readError(err error) error {
	var known *apierror.APIError
	var local *tempfile.Error
	var corrupt base64.CorruptInputError
	switch {
	case errors.As(err, &known), errors.As(err, &local):
		return err
	case errors.As(err, &corrupt):
		return errInvalidVideo
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return apierror.InvalidResponse("Google Vertex returned an incomplete video operation.")
	default:
		return apierror.ProviderTransportError(err, providerName)
	}
}
