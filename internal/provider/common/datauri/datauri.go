// Package datauri reads the data: URIs that clients use to send media inline.
package datauri

import (
	"encoding/base64"
	"errors"
	"mime"
	"net/url"
	"strings"
)

var errMalformed = errors.New("malformed data URI")

// Is reports whether value is a data URI rather than a remote location.
func Is(value string) bool {
	return len(value) >= 5 && strings.EqualFold(value[:5], "data:")
}

// Parse returns the media type of a data URI and its content as standard
// base64. The media type is empty when the URI does not state one.
func Parse(value string) (mediaType, encoded string, err error) {
	if !Is(value) {
		return "", "", errMalformed
	}
	header, content, found := strings.Cut(value[5:], ",")
	if !found || content == "" {
		return "", "", errMalformed
	}
	parameters, isBase64 := cutSuffixFold(header, ";base64")
	if parameters != "" {
		if mediaType, _, err = mime.ParseMediaType(parameters); err != nil {
			return "", "", errMalformed
		}
	}
	if isBase64 {
		if encoded, err = NormalizeBase64(content); err != nil {
			return "", "", errMalformed
		}
		return mediaType, encoded, nil
	}
	decoded, err := url.PathUnescape(content)
	if err != nil {
		return "", "", errMalformed
	}
	return mediaType, base64.StdEncoding.EncodeToString([]byte(decoded)), nil
}

// NormalizeBase64 returns content in standard Base64. It accepts the variants that
// browsers and clients produce: escaped characters, the URL-safe alphabet, and missing
// padding.
func NormalizeBase64(content string) (string, error) {
	if strings.Contains(content, "%") {
		unescaped, err := url.PathUnescape(content)
		if err != nil {
			return "", err
		}
		content = unescaped
	}
	content = strings.TrimRight(content, "=")
	encoding := base64.RawStdEncoding
	if strings.ContainsAny(content, "-_") {
		encoding = base64.RawURLEncoding
	}
	decoded, err := encoding.DecodeString(content)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(decoded), nil
}

func cutSuffixFold(value, suffix string) (string, bool) {
	cut := len(value) - len(suffix)
	if cut < 0 || !strings.EqualFold(value[cut:], suffix) {
		return value, false
	}
	return value[:cut], true
}
