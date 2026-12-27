package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestRetryAfter(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]time.Duration{
		"":                              0,
		"0":                             0,
		"1":                             time.Second,
		" 30 ":                          30 * time.Second,
		"2147483647":                    2147483647 * time.Second,
		"2147483648":                    0,
		"99999999999999999999999":       0,
		"-5":                            0,
		"1.5":                           0,
		"soon":                          0,
		"Wed, 21 Oct 2026 07:28:00 GMT": 0,
	} {
		if got := retryAfter(value); got != want {
			t.Errorf("retryAfter(%q) = %s, want %s", value, got, want)
		}
	}
}

func TestAPIErrorCarriesResponseMetadata(t *testing.T) {
	t.Parallel()
	server := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "req_429")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit","future":1},"more":true}`)
	})
	client := newTestClient(t, server.URL)
	_, unary := client.CreateChatCompletion(context.Background(), &ChatCompletionRequest{})
	_, stream := client.StreamChatCompletion(context.Background(), &ChatCompletionRequest{})
	_, upload := client.UploadFile(context.Background(), &FileUploadRequest{File: []byte("x"), IdempotencyKey: "upload-1"})
	for name, err := range map[string]error{"unary": unary, "stream": stream, "upload": upload} {
		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			t.Errorf("%s: error = %#v", name, err)
			continue
		}
		if apiErr.StatusCode != http.StatusTooManyRequests || apiErr.Code != "rate_limit" || apiErr.Type != "rate_limit_error" ||
			apiErr.Message != "slow down" || apiErr.RequestID != "req_429" || apiErr.RetryAfter != 7*time.Second {
			t.Errorf("%s: error = %#v", name, apiErr)
		}
		if wantKey := map[string]string{"upload": "upload-1"}[name]; apiErr.IdempotencyKey != wantKey {
			t.Errorf("%s: idempotency key = %q, want %q", name, apiErr.IdempotencyKey, wantKey)
		}
	}
}

func TestAPIErrorWithoutEnvelope(t *testing.T) {
	t.Parallel()
	for body, message := range map[string]string{
		"":                       "Bad Gateway",
		"upstream is down":       "upstream is down",
		`{"error":{}}`:           `{"error":{}}`,
		`{"error":"plain text"}`: `{"error":"plain text"}`,
	} {
		server := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, body)
		})
		_, err := newTestClient(t, server.URL).ListModels(context.Background(), false)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Message != message || apiErr.Type != "api_error" || string(apiErr.Body) != body {
			t.Errorf("body %q: error = %#v", body, err)
		}
	}
}

func TestStreamKeepsGatewayError(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		event string
		want  APIError
	}{
		"envelope": {
			`{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit","param":"model","details":{"a":1}}}`,
			APIError{StatusCode: 429, Type: "rate_limit_error", Code: "rate_limit", Param: "model", Message: "slow down"},
		},
		"typed envelope": {
			`{"type":"error","error":{"type":"timeout_error","message":"too slow"}}`,
			APIError{StatusCode: 504, Type: "timeout_error", Message: "too slow"},
		},
		"flat": {
			`{"type":"error","code":"provider_stream_error","message":"broken","param":null,"sequence_number":4}`,
			APIError{StatusCode: 0, Type: "api_error", Code: "provider_stream_error", Message: "broken"},
		},
		"unknown type": {
			`{"error":{"message":"new","type":"future_error","code":"future"}}`,
			APIError{StatusCode: 0, Type: "future_error", Code: "future", Message: "new"},
		},
	} {
		wire := "event: error\ndata: " + test.event + "\n\ndata: [DONE]\n\n"
		chat := newChatStreamForTest(chunkFrameForGoTest("partial", "null") + wire)
		responses := &ResponsesStream{eventStream: testEventStream(strings.NewReader("data: {\"type\":\"response.created\"}\n\n" + wire))}
		messages := &MessagesStream{eventStream: testEventStream(strings.NewReader("data: {\"type\":\"message_start\"}\n\n" + wire))}
		for protocol, stream := range map[string]interface {
			Next() bool
			Err() error
		}{"chat": chat, "responses": responses, "messages": messages} {
			if !stream.Next() || stream.Next() {
				t.Errorf("%s, %s: the stream did not deliver exactly one event", name, protocol)
			}
			var got *APIError
			if !errors.As(stream.Err(), &got) {
				t.Errorf("%s, %s: error = %#v", name, protocol, stream.Err())
				continue
			}
			if got.StatusCode != test.want.StatusCode || got.Type != test.want.Type || got.Code != test.want.Code ||
				got.Param != test.want.Param || got.Message != test.want.Message || got.RequestID != testRequestID || string(got.Body) != test.event {
				t.Errorf("%s, %s: error = %#v", name, protocol, got)
			}
		}
	}
}

func TestEventsWithoutErrorAreNotErrors(t *testing.T) {
	t.Parallel()
	stream := newChatStreamForTest(`data: {"error":null,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n")
	if !stream.Next() || stream.Next() || stream.Err() != nil {
		t.Fatalf("error = %v", stream.Err())
	}
	failed := &ResponsesStream{eventStream: testEventStream(strings.NewReader(
		`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"provider_error","message":"broken"}}}` + "\n\n"))}
	if !failed.Next() || failed.Event().Response.Error.Code != "provider_error" || failed.Next() || failed.Err() != nil {
		t.Fatalf("event = %#v, error = %v", failed.Event(), failed.Err())
	}
}

func TestRequestErrorHidesTheURL(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, "http://127.0.0.1:1", WithTimeout(time.Second))
	_, _, err := client.DownloadFileContent(context.Background(), "http://127.0.0.1:1/file?signature=secret")
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || requestErr.Path != "/file" || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error = %v", err)
	}
	if _, _, err := client.DownloadFileContent(context.Background(), "http://[::1/file?signature=secret"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("invalid URL: error = %v", err)
	}
}

func TestUnreadableResponseKeepsRequestDetails(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, "https://gateway.example", WithHTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusCreated,
			Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"req_cut"}},
			Body:       io.NopCloser(io.MultiReader(strings.NewReader(`{"job_id":`), iotest.ErrReader(io.ErrUnexpectedEOF))),
		}, nil
	})}))
	_, err := client.CreateVideoGeneration(context.Background(), &VideoGenerationRequest{Duration: 5})
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("error = %#v", err)
	}
	if requestErr.Method != http.MethodPost || requestErr.Path != "/v1/videos" || requestErr.RequestID != "req_cut" || requestErr.IdempotencyKey == "" {
		t.Fatalf("error = %#v", requestErr)
	}
}
