package mediaresponse

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const (
	videoAsset                          = "video asset"
	videoSniffBytes               int64 = 512
	maxConsecutiveEmptyVideoReads       = 100
)

// Stream is a validated, exclusively owned provider response stream. Close
// ownership transfers to the caller only when PrepareVideoStream succeeds.
type Stream struct {
	Body          io.ReadCloser
	ContentLength int64
	ContentType   string
}

// PrepareVideoStream validates response framing and media metadata, reads only
// a bounded signature prefix, and returns a constant-memory body. The body
// enforces the byte ceiling and declared-length integrity while it is consumed.
// On every error this function marks and closes the provider response itself.
func PrepareVideoStream(resp *http.Response, maxBytes int64, provider, fallbackContentType string) (*Stream, error) {
	body := resp.Body
	fail := func(err error) (*Stream, error) {
		transport.MarkProviderResponseFailure(body, err)
		_ = body.Close()
		return nil, err
	}
	if resp.ContentLength == 0 {
		return fail(invalidVideoStream(provider, "returned an empty video asset"))
	}
	if resp.ContentLength > maxBytes {
		return fail(TooLarge(provider, videoAsset, maxBytes))
	}

	declaredType, err := normalizedVideoContentType(resp.Header.Get("Content-Type"))
	fallbackType, fallbackErr := normalizedVideoContentType(fallbackContentType)
	if err != nil || fallbackErr != nil {
		return fail(notAVideo(provider, "returned an unsupported media type for its video asset"))
	}

	// One extra byte makes an asset smaller than the sniff window fail before
	// gateway headers are committed when its configured ceiling is crossed.
	window := min(maxBytes, videoSniffBytes) + 1
	prefix, err := io.ReadAll(io.LimitReader(body, window))
	n := int64(len(prefix))
	complete := n < window
	switch {
	case err != nil:
		return fail(readError(err, provider, videoAsset))
	case n > maxBytes:
		return fail(TooLarge(provider, videoAsset, maxBytes))
	case n == 0:
		return fail(invalidVideoStream(provider, "returned an empty video asset"))
	case resp.ContentLength >= 0 && (n > resp.ContentLength || complete && n != resp.ContentLength):
		return fail(invalidVideoStream(provider, "returned a truncated video asset"))
	}

	sniffedType := strings.ToLower(strings.TrimSpace(http.DetectContentType(prefix)))
	if dangerousVideoSniff(sniffedType) {
		return fail(notAVideo(provider, "returned content that was not a video asset"))
	}
	if !strings.HasPrefix(declaredType, "video/") {
		declaredType = "" // storage services call any file an octet stream
	}
	if !strings.HasPrefix(sniffedType, "video/") {
		sniffedType = ""
	}

	contentLength := resp.ContentLength
	if contentLength < 0 && complete {
		contentLength = n
	}
	video := &videoBody{Closer: body, response: body, rest: bytes.NewReader(prefix), left: contentLength, exact: true, maxBytes: maxBytes, provider: provider}
	if !complete {
		video.rest = io.MultiReader(video.rest, body)
	}
	if contentLength < 0 {
		video.left, video.exact = maxBytes, false
	}
	return &Stream{
		Body:          video,
		ContentLength: contentLength,
		ContentType:   cmp.Or(declaredType, sniffedType, fallbackType, "application/octet-stream"),
	}, nil
}

func normalizedVideoContentType(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return "", err
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if strings.HasPrefix(mediaType, "video/") || mediaType == "application/octet-stream" || mediaType == "binary/octet-stream" {
		return mediaType, nil
	}
	return "", fmt.Errorf("unsupported media type %q", mediaType)
}

func dangerousVideoSniff(mediaType string) bool {
	if strings.HasPrefix(mediaType, "text/") || strings.HasPrefix(mediaType, "image/") || strings.HasPrefix(mediaType, "audio/") {
		return true
	}
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") ||
		mediaType == "application/xml" || strings.HasSuffix(mediaType, "+xml")
}

func notAVideo(provider, reason string) *apierror.APIError {
	return apierror.NewError(http.StatusBadGateway, "provider_error", "provider_media_type_invalid", "", provider+" "+reason+".")
}

func invalidVideoStream(provider, reason string) *apierror.APIError {
	return apierror.InvalidResponse(provider + " " + reason + ".")
}

// videoBody ends with an error unless it is as long as the provider has declared, or
// no longer than allowed if the provider has not declared anything.
type videoBody struct {
	io.Closer
	response io.Reader // that a failure is attributed to
	rest     io.Reader
	left     int64 // bytes that may still come
	exact    bool  // whether all of them have to
	maxBytes int64
	provider string
	empty    int   // reads in a row that brought nothing
	err      error // that ended the body
}

func (b *videoBody) Read(p []byte) (int, error) {
	if len(p) == 0 || b.err != nil {
		return 0, b.err
	}
	most := b.left
	if !b.exact {
		most++ // to see whether the body is too long
	}
	n, err := b.rest.Read(p[:min(int64(len(p)), most)])
	b.left -= int64(n)
	b.empty++
	if n > 0 {
		b.empty = 0
	}
	switch {
	case b.left < 0:
		n, err = n-1, TooLarge(b.provider, videoAsset, b.maxBytes)
	case b.exact && b.left == 0:
		err = io.EOF
	case b.exact && errors.Is(err, io.EOF):
		err = invalidVideoStream(b.provider, "returned a truncated video asset")
	case err != nil && !errors.Is(err, io.EOF):
		err = readError(err, b.provider, videoAsset)
	case err == nil && b.empty == maxConsecutiveEmptyVideoReads:
		err = invalidVideoStream(b.provider, "stopped making video asset read progress")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		b.MarkProviderResponseFailure(err)
	}
	b.err = err
	return n, err
}

// MarkProviderResponseFailure implements [transport.ResponseFailureMarker].
func (b *videoBody) MarkProviderResponseFailure(err error) {
	transport.MarkProviderResponseFailure(b.response, err)
}
