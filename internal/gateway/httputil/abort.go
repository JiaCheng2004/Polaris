package httputil

import "net/http"

// AbortCommittedResponse terminates a response after headers or body bytes have
// been written and a structured error can no longer be sent safely. The
// net/http server recognizes ErrAbortHandler and resets the HTTP/2 stream or
// closes the HTTP/1 connection without logging a stack trace.
func AbortCommittedResponse() {
	panic(http.ErrAbortHandler) //nolint:forbidigo // the only way to tell the server
}
