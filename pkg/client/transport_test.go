package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// wrappedTransport hides the http.Transport, as instrumentation libraries do.
type wrappedTransport struct{ http.RoundTripper }

// forBothTransports runs test with a client that has the default timeout.
func forBothTransports(t *testing.T, handler http.HandlerFunc, test func(*testing.T, *Client)) {
	t.Parallel()
	for name, wrap := range map[string]func(*http.Transport) http.RoundTripper{
		"plain transport":   func(transport *http.Transport) http.RoundTripper { return transport },
		"wrapped transport": func(transport *http.Transport) http.RoundTripper { return wrappedTransport{transport} },
	} {
		t.Run(name, func(t *testing.T) {
			testWithFakeClock(t, handler, func(t *testing.T, _ *memoryNetwork, transport *http.Transport) {
				test(t, newTestClient(t, "http://gateway.example", WithHTTPClient(&http.Client{Transport: wrap(transport)})))
			})
		})
	}
}

// writeSlowly sends the parts of a response with a pause after each.
func writeSlowly(w http.ResponseWriter, pause time.Duration, parts ...string) {
	for _, part := range parts {
		_, _ = io.WriteString(w, part)
		w.(http.Flusher).Flush()
		time.Sleep(pause)
	}
}

func TestLongTransfersOutliveTheTimeout(t *testing.T) {
	forBothTransports(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			writeSlowly(w, 10*time.Minute, ": keep-alive\n\n", chunkFrameForGoTest("a", "null"), chunkFrameForGoTest("b", `"stop"`)+"data: [DONE]\n\n")
		case "/v1/videos/vid_1/content":
			w.Header().Set("Content-Type", "video/mp4")
			writeSlowly(w, 10*time.Minute, "a", "b", "c")
		case "/content":
			writeSlowly(w, 10*time.Minute, "a", "b", "c")
		}
	}, func(t *testing.T, client *Client) {
		stream, err := client.StreamChatCompletion(t.Context(), &ChatCompletionRequest{})
		if err != nil {
			t.Fatalf("StreamChatCompletion() error = %v", err)
		}
		text := ""
		for stream.Next() {
			text += stream.Chunk().Choices[0].Delta.Content
		}
		if stream.Err() != nil || text != "ab" {
			t.Errorf("stream = %q, %v", text, stream.Err())
		}
		if video, err := client.GetVideoGenerationContent(t.Context(), "vid_1"); err != nil || string(video.Data) != "abc" {
			t.Errorf("video = %v, %v", video, err)
		}
		if data, _, err := client.DownloadFileContent(t.Context(), "/content"); err != nil || string(data) != "abc" {
			t.Errorf("file = %q, %v", data, err)
		}
	})
}

func TestTimeoutLimitsTheWaitForHeaders(t *testing.T) {
	forBothTransports(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}, func(t *testing.T, client *Client) {
		ctx := t.Context()
		for call, request := range map[string]func() error{
			"unary":    func() error { _, err := client.ListModels(ctx, false); return err },
			"stream":   func() error { _, err := client.StreamChatCompletion(ctx, &ChatCompletionRequest{}); return err },
			"upload":   func() error { _, err := client.UploadFile(ctx, &FileUploadRequest{File: []byte("x")}); return err },
			"download": func() error { _, _, err := client.DownloadFileContent(ctx, "/content"); return err },
		} {
			started := time.Now()
			err := request()
			var requestErr *RequestError
			var netErr net.Error
			if !errors.As(err, &requestErr) || !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &netErr) || !netErr.Timeout() {
				t.Errorf("%s: error = %#v", call, err)
			}
			if waited := time.Since(started); waited != defaultTimeout {
				t.Errorf("%s: the request failed after %s", call, waited)
			}
		}
	})
}

// uploadSlowly sends four bytes in 40 minutes.
func uploadSlowly(ctx context.Context, client *Client) (*FileObject, error) {
	reader, writer := io.Pipe()
	go func() {
		for range 4 {
			_, _ = writer.Write([]byte("x"))
			time.Sleep(10 * time.Minute)
		}
		_ = writer.Close()
	}()
	return client.UploadFileReader(ctx, &FileReaderUploadRequest{Reader: reader, Size: 4})
}

func TestTimeoutDoesNotLimitAnUpload(t *testing.T) {
	forBothTransports(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"file_1"}`)
	}, func(t *testing.T, client *Client) {
		if file, err := uploadSlowly(t.Context(), client); err != nil || file.ID != "file_1" {
			t.Errorf("file = %v, error = %v", file, err)
		}
	})
}

func TestTimeoutStartsAfterAnUpload(t *testing.T) {
	forBothTransports(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}, func(t *testing.T, client *Client) {
		started := time.Now()
		_, err := uploadSlowly(t.Context(), client)
		if waited := time.Since(started); !errors.Is(err, context.DeadlineExceeded) || waited != 40*time.Minute+defaultTimeout {
			t.Errorf("error = %v after %s", err, waited)
		}
	})
}

// blockingReader returns some data and then blocks until the test ends.
type blockingReader struct {
	data io.Reader
	done <-chan struct{}
}

func (r blockingReader) Read(p []byte) (int, error) {
	if n, err := r.data.Read(p); err == nil {
		return n, nil
	}
	<-r.done
	return 0, io.EOF
}

func TestRejectedUploadReturnsTheGatewayError(t *testing.T) {
	t.Parallel()
	server := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"bad key","type":"authentication_error","code":"invalid_api_key"}}`)
	})
	const size = 32 << 20
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	for name, reader := range map[string]io.Reader{
		"large file":     bytes.NewReader(make([]byte, size)),
		"blocked reader": blockingReader{data: strings.NewReader("start"), done: done},
	} {
		client := newTestClient(t, server.URL)
		_, err := client.UploadFileReader(context.Background(), &FileReaderUploadRequest{Reader: reader, Size: size})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || apiErr.Code != "invalid_api_key" {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestUploadStopsReadingAfterItReturns(t *testing.T) {
	t.Parallel()
	body, err := newUploadBody(&FileReaderUploadRequest{Reader: strings.NewReader("data"), Size: 4})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(body.Close(), body.Close()); err != nil {
		t.Fatal(err)
	}
	if n, err := body.Read(make([]byte, 8)); n != 0 || err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("Read() after Close() = %d, %v", n, err)
	}
}

func TestUploadReturnsTheReaderError(t *testing.T) {
	t.Parallel()
	server := newTestServer(t, func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) })
	broken := errors.New("disk failure")
	reader, writer := io.Pipe()
	go func() {
		_, _ = writer.Write([]byte("abc"))
		_ = writer.CloseWithError(broken)
	}()
	_, err := newTestClient(t, server.URL).UploadFileReader(context.Background(), &FileReaderUploadRequest{Reader: reader, Size: 4})
	if !errors.Is(err, broken) {
		t.Fatalf("error = %v", err)
	}
}

func TestCallerCanAbortEveryRequest(t *testing.T) {
	forBothTransports(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			writeSlowly(w, 0, chunkFrameForGoTest("a", "null"))
		}
		<-r.Context().Done()
	}, func(t *testing.T, client *Client) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		if _, err := client.ListModels(ctx, false); !errors.Is(err, context.Canceled) {
			t.Errorf("before the response: error = %v", err)
		}

		ctx, cancel = context.WithCancel(t.Context())
		stream, err := client.StreamChatCompletion(ctx, &ChatCompletionRequest{})
		if err != nil || !stream.Next() {
			t.Fatalf("stream did not start: %v", err)
		}
		time.AfterFunc(time.Second, cancel)
		if stream.Next() || !errors.Is(stream.Err(), context.Canceled) {
			t.Errorf("inside the stream: error = %v", stream.Err())
		}

		ctx, cancel = context.WithCancel(t.Context())
		cancel()
		if _, err := client.UploadFile(ctx, &FileUploadRequest{File: []byte("x")}); !errors.Is(err, context.Canceled) {
			t.Errorf("before the request: error = %v", err)
		}
	})
}

func TestClosingAStreamEndsTheRequest(t *testing.T) {
	t.Parallel()
	ended := false
	testWithFakeClock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeSlowly(w, 0, chunkFrameForGoTest("a", "null"))
		<-r.Context().Done()
		ended = true
	}, func(t *testing.T, _ *memoryNetwork, transport *http.Transport) {
		client := newTestClient(t, "http://gateway.example", WithHTTPClient(&http.Client{Transport: transport}))
		stream, err := client.StreamChatCompletion(t.Context(), &ChatCompletionRequest{})
		if err != nil || !stream.Next() {
			t.Fatalf("stream did not start: %v", err)
		}
		if err := errors.Join(stream.Close(), stream.Close()); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		synctest.Sleep(time.Second) // net/http reads on for a moment, hoping to reuse the connection
		if !ended {
			t.Fatal("the request is still running")
		}
		if stream.Next() || stream.Err() != nil {
			t.Fatalf("a closed stream continued: %v", stream.Err())
		}
	})
}

func TestCompleteStreamsReuseTheConnection(t *testing.T) {
	t.Parallel()
	const settling = 20 * time.Millisecond // that the gateway needs after its last event
	testWithFakeClock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		final := "data: {\"type\":\"response.completed\"}\n\n"
		if r.URL.Path == "/v1/chat/completions" {
			final = chunkFrameForGoTest("a", `"stop"`) + "data: [DONE]\n\n"
		}
		writeSlowly(w, settling, final)
	}, func(t *testing.T, network *memoryNetwork, transport *http.Transport) {
		client := newTestClient(t, "http://gateway.example", WithHTTPClient(&http.Client{Transport: transport}))
		for range 5 {
			chat, err := client.StreamChatCompletion(t.Context(), &ChatCompletionRequest{})
			if err != nil {
				t.Fatal(err)
			}
			for chat.Next() {
			}
			synctest.Sleep(settling)
			responses, err := client.StreamResponse(t.Context(), &ResponsesRequest{})
			if err != nil {
				t.Fatal(err)
			}
			responses.Next() // the caller stops at the final event
			if err := errors.Join(chat.Err(), responses.Err(), responses.Close()); err != nil {
				t.Fatal(err)
			}
			synctest.Sleep(settling)
		}
		if network.dialed != 1 {
			t.Fatalf("10 streams used %d connections", network.dialed)
		}
	})
}

func TestCompleteStreamDoesNotWaitForTheConnection(t *testing.T) {
	t.Parallel()
	testWithFakeClock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeSlowly(w, 0, chunkFrameForGoTest("a", `"stop"`)+"data: [DONE]\n\n")
		<-r.Context().Done()
	}, func(t *testing.T, _ *memoryNetwork, transport *http.Transport) {
		client := newTestClient(t, "http://gateway.example", WithHTTPClient(&http.Client{Transport: transport}))
		started := time.Now()
		stream, err := client.StreamChatCompletion(t.Context(), &ChatCompletionRequest{})
		if err != nil {
			t.Fatal(err)
		}
		for stream.Next() {
		}
		if waited := time.Since(started); stream.Err() != nil || waited != 0 {
			t.Fatalf("the stream ended after %s with %v", waited, stream.Err())
		}
	})
}

func TestBaseURLPrefixIsKept(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var paths []string
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		paths = append(paths, r.URL.RequestURI())
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("%s: Authorization = %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	})
	client := newTestClient(t, server.URL+"/polaris/", WithAPIKey("secret"))
	ctx := context.Background()
	if _, err := client.ListModels(ctx, true); err != nil {
		t.Fatal(err)
	}
	for _, contentURL := range []string{"/v1/files/id/content?token=a%2Fb", "v1/files/id/content", "//evil.example/file", server.URL + "/elsewhere"} {
		if _, _, err := client.DownloadFileContent(ctx, contentURL); err != nil {
			t.Fatal(err)
		}
	}
	want := "/polaris/v1/models?include_aliases=true /polaris/v1/files/id/content?token=a%2Fb /polaris/v1/files/id/content /polaris/evil.example/file /elsewhere"
	if got := strings.Join(paths, " "); got != want {
		t.Fatalf("paths = %s\nwant    %s", got, want)
	}
}

func TestIDsCannotChangeThePath(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var paths []string
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	})
	client := newTestClient(t, server.URL)
	ctx := context.Background()
	const id, escaped = "../a b?x=1#y", "..%2Fa%20b%3Fx=1%23y"
	budget := &UpdateHardBudgetRequest{Name: "n", LimitNanos: "1", Window: BudgetWindowDaily, ExpectedVersion: 1}
	for want, request := range map[string]func(string) error{
		"GET /v1/videos/" + escaped:                             func(id string) error { _, err := client.GetVideoGeneration(ctx, id); return err },
		"DELETE /v1/videos/" + escaped:                          func(id string) error { return client.CancelVideoGeneration(ctx, id) },
		"GET /v1/files/" + escaped:                              func(id string) error { _, err := client.GetFile(ctx, id); return err },
		"DELETE /v1/files/" + escaped:                           func(id string) error { return client.DeleteFile(ctx, id) },
		"DELETE /v1/keys/" + escaped:                            func(id string) error { return client.DeleteKey(ctx, id) },
		"DELETE /v1/virtual_keys/" + escaped:                    func(id string) error { return client.DeleteVirtualKey(ctx, id) },
		"DELETE /v1/api-keys/" + escaped:                        func(id string) error { return client.RevokeProjectAPIKey(ctx, id) },
		"DELETE /v1/service-accounts/" + escaped:                func(id string) error { return client.RevokeServiceAccount(ctx, id) },
		"PATCH /v1/budgets/" + escaped:                          func(id string) error { _, err := client.UpdateHardBudget(ctx, id, budget); return err },
		"DELETE /v1/budgets/" + escaped + "?expected_version=1": func(id string) error { return client.ArchiveHardBudget(ctx, id, 1) },
	} {
		paths = nil
		for _, invalid := range []string{"", " ", ".", "..", " .. "} {
			if err := request(invalid); err == nil || len(paths) != 0 {
				t.Errorf("%s: the ID %q was accepted", want, invalid)
			}
		}
		if err := request(id); err != nil {
			t.Errorf("%s: error = %v", want, err)
		}
		if got := strings.Join(paths, " "); got != want {
			t.Errorf("request = %s, want %s", got, want)
		}
	}
	paths = nil
	_, _ = client.GetVideoGenerationContent(ctx, id)
	if got := strings.Join(paths, " "); got != "GET /v1/videos/"+escaped+"/content" {
		t.Errorf("request = %s", got)
	}
}

func TestCreatingRequestsCarryAnIdempotencyKey(t *testing.T) {
	t.Parallel()
	var sent atomic.Value
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		sent.Store(r.Header.Get("Idempotency-Key"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"busy","type":"internal_error"}}`)
	})
	client := newTestClient(t, server.URL)
	ctx := context.Background()
	video := &VideoGenerationRequest{Duration: 5}
	budget := &CreateHardBudgetRequest{Name: "n", LimitNanos: "1", Window: BudgetWindowDaily}
	for name, request := range map[string]func(key string) error{
		"video": func(key string) error {
			_, err := client.CreateVideoGenerationWithOptions(ctx, video, &VideoGenerationOptions{IdempotencyKey: key})
			return err
		},
		"upload": func(key string) error {
			_, err := client.UploadFile(ctx, &FileUploadRequest{File: []byte("x"), IdempotencyKey: key})
			return err
		},
		"upload by URL": func(key string) error {
			_, err := client.UploadFileURL(ctx, &FileURLUploadRequest{URL: "https://example.com/a", IdempotencyKey: key})
			return err
		},
		"service account": func(key string) error {
			_, err := client.CreateServiceAccountWithOptions(ctx, &CreateServiceAccountRequest{DisplayName: "n"}, &ControlPlaneCreateOptions{IdempotencyKey: key})
			return err
		},
		"API key": func(key string) error {
			_, err := client.CreateProjectAPIKeyWithOptions(ctx, &CreateProjectAPIKeyRequest{Name: "n", PrincipalID: "p"}, &ControlPlaneCreateOptions{IdempotencyKey: key})
			return err
		},
		"budget": func(key string) error {
			_, err := client.CreateHardBudgetWithOptions(ctx, budget, &ControlPlaneCreateOptions{IdempotencyKey: key})
			return err
		},
	} {
		keys := map[string]bool{}
		for _, key := range []string{"", "", "caller-key"} {
			var apiErr *APIError
			if err := request(key); !errors.As(err, &apiErr) {
				t.Fatalf("%s: error = %v", name, err)
			}
			if got := sent.Load(); got == "" || got != apiErr.IdempotencyKey || key != "" && got != key {
				t.Errorf("%s: sent %q, reported %q, wanted %q", name, got, apiErr.IdempotencyKey, key)
			}
			keys[apiErr.IdempotencyKey] = true
		}
		if len(keys) != 3 {
			t.Errorf("%s: generated keys are not unique: %v", name, keys)
		}
		for _, invalid := range []string{" ", "\t\n", strings.Repeat("x", 256), "a\nb", "a\x00b", "a\u0085b"} {
			sent.Store("")
			if err := request(invalid); err == nil || sent.Load() != "" {
				t.Errorf("%s: key %q was accepted", name, invalid)
			}
		}
	}

	for name, request := range map[string]func() error{
		"video": func() error { _, err := client.CreateVideoGeneration(ctx, video); return err },
		"service account": func() error {
			_, err := client.CreateServiceAccount(ctx, &CreateServiceAccountRequest{DisplayName: "n"})
			return err
		},
	} {
		if err := request(); err == nil || sent.Load() == "" {
			t.Errorf("%s: no generated key", name)
		}
	}
	// These requests cannot be repeated safely, so a key would promise too much.
	if _, err := client.CreateChatCompletion(ctx, &ChatCompletionRequest{}); err == nil || sent.Load() != "" {
		t.Errorf("a chat completion was sent with key %q", sent.Load())
	}
}

func TestPurgeSemanticCacheSendsAnObject(t *testing.T) {
	t.Parallel()
	var body []byte
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"cache.purge","purged":0}`)
	})
	if _, err := newTestClient(t, server.URL).PurgeSemanticCache(context.Background(), nil); err != nil || string(body) != "{}" {
		t.Fatalf("body = %s, error = %v", body, err)
	}
}

func TestResponsesTolerateUnknownMembersAndNullLists(t *testing.T) {
	t.Parallel()
	server := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","data":null,"future":{"a":[1]},"has_more":true,"next_cursor":"`+r.URL.Query().Get("cursor")+`x"}`)
	})
	client := newTestClient(t, server.URL)
	ctx := context.Background()
	files, err := client.ListFiles(ctx, nil)
	if err != nil || len(files.Data) != 0 {
		t.Fatalf("files = %#v, error = %v", files, err)
	}
	// Follow the pages of a list with a cursor.
	cursor := ""
	for range 3 {
		page, err := client.ListServiceAccountsPage(ctx, &ListServiceAccountsParams{Cursor: cursor})
		if err != nil || !page.HasMore {
			t.Fatalf("page = %#v, error = %v", page, err)
		}
		cursor = page.NextCursor
	}
	if cursor != "xxx" {
		t.Fatalf("cursor = %q", cursor)
	}
}

func TestHostedToolHasNoFunction(t *testing.T) {
	t.Parallel()
	payload, err := json.Marshal([]ToolDefinition{
		{Type: "hosted", Hosted: &HostedToolSpec{Name: "web_search"}},
		{Type: "function", Function: FunctionDefinition{Name: "lookup"}},
	})
	if want := `[{"type":"hosted","hosted":{"name":"web_search"}},{"type":"function","function":{"name":"lookup"}}]`; err != nil || string(payload) != want {
		t.Fatalf("tools = %s, error = %v", payload, err)
	}
}
