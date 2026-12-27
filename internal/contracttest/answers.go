package contracttest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// Answers returns a handler that answers every operation of the contract with an example of
// success, or with an example of an event if the caller accepts them. The test fails when a
// request is for something else.
func Answers(t testing.TB) http.Handler {
	t.Helper()
	contract, err := load()
	if err != nil {
		t.Fatalf("read the contract: %v", err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // Handler checks what has been read.
		if !contract.answer(w, r) {
			t.Errorf("the contract has no operation %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
}

func (d *document) answer(w http.ResponseWriter, r *http.Request) bool {
	operation, _ := d.operation(r.Method, r.URL.Path)
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusNoContent} {
		description := d.get(operation, "responses", strconv.Itoa(status))
		if description.value == nil {
			continue
		}
		content, contentType, body := d.get(description, "content"), "", []byte(nil)
		for contentType = range content.value { // One that is not JSON can be empty.
			break
		}
		if media := d.get(content, "application/json"); media.value != nil {
			contentType = "application/json"
			body, _ = json.Marshal(d.body(media))
		}
		if media := d.get(content, "text/event-stream"); media.value != nil && strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			contentType = "text/event-stream"
			event, _ := json.Marshal(d.body(media))
			body = fmt.Appendf(nil, "data: %s\n\n", event)
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return true
	}
	return false
}
