// Package remotemedia reads the media that clients refer to, for providers that
// accept it only as part of the request.
package remotemedia

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/datauri"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

// Client sends requests to hosts that a caller of the gateway chose. It has to
// enforce the egress policy, as transport.SSRFClient does.
type Client interface {
	Do(*http.Request) (*http.Response, error)
}

// Scheme returns the scheme of a reference in lower case, or nothing when the
// reference is not a URI, such as bare base64.
func Scheme(reference string) string {
	const longest = len("https:")
	scheme, _, found := strings.Cut(reference[:min(len(reference), longest)], ":")
	if !found {
		return ""
	}
	return strings.ToLower(scheme)
}

// maxTotalBytes bounds the images of one request together. All of them are in memory at
// the same time, several times over while the request is encoded.
const maxTotalBytes int64 = 32 << 20

// Images loads the images of one request.
type Images struct {
	client   Client
	maxBytes int64 // of one image
	left     int64 // for all that follow
}

// NewImages returns a loader for images of up to maxBytes each.
func NewImages(client Client, maxBytes int64) *Images {
	return &Images{client: client, maxBytes: maxBytes, left: maxTotalBytes}
}

// Load is like [LoadImage] and also bounds what all images hold together.
func (i *Images) Load(ctx context.Context, reference, field string) (mediaType, encoded string, err error) {
	limit := min(i.maxBytes, i.left)
	mediaType, encoded, err = LoadImage(ctx, i.client, reference, field, limit)
	if limit < i.maxBytes && err != nil && apierror.From(err).Code == "media_too_large" {
		return "", "", apierror.InvalidRequest("media_too_large", field, fmt.Sprintf("The images of a request may have %d MiB together.", maxTotalBytes>>20))
	}
	i.left -= int64(base64.StdEncoding.DecodedLen(len(encoded)))
	return mediaType, encoded, err
}

// LoadImage returns the media type and the base64 content of an image that is
// given as a data URI or an HTTP URL. Errors name the request field at fault.
func LoadImage(ctx context.Context, client Client, reference, field string, maxBytes int64) (mediaType, encoded string, err error) {
	if !datauri.Is(reference) {
		mediaType, content, err := Fetch(ctx, client, reference, field, maxBytes)
		return mediaType, base64.StdEncoding.EncodeToString(content), err
	}
	mediaType, encoded, err = datauri.Parse(reference)
	if err != nil {
		return "", "", apierror.InvalidRequest("invalid_image_data_uri", field, "The image data URI is malformed.")
	}
	if int64(base64.StdEncoding.DecodedLen(len(encoded))) > maxBytes+2 {
		return "", "", tooLarge(field, maxBytes)
	}
	if mediaType == "" {
		start, _ := base64.StdEncoding.DecodeString(encoded[:min(len(encoded), 684)])
		mediaType = sniff(start)
	}
	return mediaType, encoded, nil
}

// Fetch returns the content behind a URL and its media type. What goes wrong is
// for the caller to fix, so the errors name the request field that holds the
// URL and do not suggest another provider.
func Fetch(ctx context.Context, client Client, rawURL, field string, maxBytes int64) (mediaType string, content []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", nil, unavailable(field, "The URL is not valid.")
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, fetchError(ctx, err, field)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", nil, unavailable(field, fmt.Sprintf("The server at this URL answered with status %d.", resp.StatusCode))
	}
	if content, err = io.ReadAll(io.LimitReader(resp.Body, maxBytes+1)); err != nil {
		return "", nil, fetchError(ctx, err, field)
	}
	if int64(len(content)) > maxBytes {
		return "", nil, tooLarge(field, maxBytes)
	}
	mediaType, _, _ = mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType == "" || mediaType == "application/octet-stream" {
		mediaType = sniff(content)
	}
	return mediaType, content, nil
}

func sniff(content []byte) string {
	mediaType, _, _ := mime.ParseMediaType(http.DetectContentType(content))
	return mediaType
}

func fetchError(ctx context.Context, err error, field string) error {
	switch {
	case transport.IsUnsafeURL(err):
		return apierror.InvalidRequest("media_url_not_allowed", field, "The gateway does not fetch from this URL.")
	case ctx.Err() != nil, errors.Is(err, execution.ErrAttemptBudgetExhausted):
		return apierror.ProviderTransportError(err, "The media server")
	default:
		return unavailable(field, "The gateway could not fetch the content at this URL.")
	}
}

func tooLarge(field string, maxBytes int64) error {
	return apierror.InvalidRequest("media_too_large", field, fmt.Sprintf("The content exceeds the limit of %d MiB.", maxBytes>>20))
}

func unavailable(field, message string) error {
	return apierror.InvalidRequest("media_unavailable", field, message)
}
