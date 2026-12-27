package httputil

import (
	"net/http"
	"testing"
)

func TestAbortCommittedResponseUsesNetHTTPSentinel(t *testing.T) {
	defer func() {
		if recovered := recover(); recovered != http.ErrAbortHandler {
			t.Fatalf("panic = %#v, want http.ErrAbortHandler", recovered)
		}
	}()

	AbortCommittedResponse()
}
