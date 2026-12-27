package mcp

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/http/httpguts"
)

const (
	maxUpstreamHeaders     = 32
	maxUpstreamHeaderBytes = 8 << 10
	maxUpstreamHeadersSize = 32 << 10
)

// connectionHeaders belong to one connection or are set by the HTTP client.
var connectionHeaders = []string{
	"Connection", "Content-Length", "Host", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

// CheckUpstreamURL returns an error if an upstream server cannot have this address.
// Credentials belong into the headers, which are never shown again.
func CheckUpstreamURL(address string) error {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || parsed.Scheme != "http" && parsed.Scheme != "https" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return errors.New("must be an absolute HTTP(S) URL without user, query and fragment")
	}
	return nil
}

// CheckUpstreamHeaders returns an error if these headers cannot be sent to an upstream
// server.
func CheckUpstreamHeaders(headers map[string]string) error {
	if len(headers) > maxUpstreamHeaders {
		return fmt.Errorf("must not have more than %d entries", maxUpstreamHeaders)
	}
	size := 0
	seen := make(map[string]bool, len(headers))
	for name, value := range headers {
		canonical := http.CanonicalHeaderKey(name)
		switch size += len(name) + len(value); {
		case !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value):
			return errors.New("must consist of valid HTTP headers")
		case slices.Contains(connectionHeaders, canonical):
			return fmt.Errorf("must not contain '%s', which belongs to the connection", canonical)
		case strings.HasPrefix(canonical, protocolHeaders):
			return fmt.Errorf("must not contain '%s', which belongs to the protocol", canonical)
		case seen[canonical]:
			return fmt.Errorf("must not contain '%s' twice", canonical)
		case len(value) > maxUpstreamHeaderBytes || size > maxUpstreamHeadersSize:
			return errors.New("must not be so large")
		}
		seen[canonical] = true
	}
	return nil
}

// subpathChars are the characters of a path that no server decodes, splits or
// treats as anything but themselves.
const subpathChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~:@=+,/"

// UpstreamURL returns the address of a path below the reviewed address of an
// upstream server. The path comes from the caller, but the request will carry the
// credentials of the operator. So it fails if any server could understand the path
// as one that is not below that address.
func UpstreamURL(base, path string) (*url.URL, error) {
	target, err := url.Parse(base)
	if err != nil {
		return nil, errors.New("the upstream URL is invalid")
	}
	if path == "" {
		return target, nil
	}
	if strings.ContainsFunc(path, func(r rune) bool { return !strings.ContainsRune(subpathChars, r) }) {
		return nil, errors.New("the path contains a character that is not allowed")
	}
	path = "/" + strings.TrimPrefix(path, "/")
	segments := strings.Split(path[1:], "/")
	for i, segment := range segments {
		if segment == "." || segment == ".." || segment == "" && i < len(segments)-1 {
			return nil, errors.New("the path must not contain empty or dot segments")
		}
	}
	// url.JoinPath would also clean the reviewed part, which must stay as it is.
	target.Path = strings.TrimRight(target.Path, "/") + path
	if target.RawPath != "" {
		target.RawPath = strings.TrimRight(target.RawPath, "/") + path
	}
	return target, nil
}
