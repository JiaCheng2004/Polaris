package google

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// api is a stand-in for the Gemini API. It answers every request with reply and
// keeps the last one.
type api struct {
	*Client
	path  string
	query string
	key   string
	body  json.RawMessage
}

func newAPI(t *testing.T, status int, reply string) *api {
	t.Helper()
	recorded := &api{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorded.path, recorded.query, recorded.key = r.URL.Path, r.URL.RawQuery, r.Header.Get("x-goog-api-key")
		recorded.body, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(server.Close)
	recorded.Client = NewClient(config.ProviderConfig{APIKey: "key", BaseURL: server.URL})
	return recorded
}

func codeOf(err error) string {
	if apiErr, ok := errors.AsType[*apierror.APIError](err); ok {
		return apiErr.Code
	}
	return ""
}

// assertJSON compares documents regardless of the order of their members.
func assertJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("invalid JSON %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatalf("invalid expectation: %v", err)
	}
	gotText, _ := json.MarshalIndent(gotValue, "", " ")
	wantText, _ := json.MarshalIndent(wantValue, "", " ")
	if string(gotText) != string(wantText) {
		t.Errorf("got %s\nwant %s", gotText, wantText)
	}
}

func user(text string) modality.ChatMessage {
	return modality.ChatMessage{Role: "user", Content: modality.NewTextContent(text)}
}

func call(id, name, arguments string) modality.ToolCall {
	return modality.ToolCall{ID: id, Type: "function", Function: modality.ToolCallFunction{Name: name, Arguments: arguments}}
}

func decodeEvents(events ...string) ([]modality.ChatChunk, error) {
	stream := make(chan modality.ChatChunk, len(events)+1)
	body := strings.NewReader("data: " + strings.Join(events, "\n\ndata: ") + "\n\n")
	err := decodeStream(context.Background(), body, "google/model", stream)
	close(stream)
	var chunks []modality.ChatChunk
	for chunk := range stream {
		chunks = append(chunks, chunk)
	}
	return chunks, err
}
