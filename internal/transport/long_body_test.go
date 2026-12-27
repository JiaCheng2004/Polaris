package transport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
)

func TestDoLongBodyDoesNotApplyClientTimeoutAfterResponseHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(75 * time.Millisecond)
		_, _ = io.WriteString(w, "complete")
	}))
	defer server.Close()

	ctx, cancel := execution.WithScope(context.Background(), 1, time.Second, 250*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := WrapHTTPClient(&http.Client{
		Timeout:   20 * time.Millisecond,
		Transport: server.Client().Transport,
	})

	resp, err := DoLongBody(client, req)
	if err != nil {
		t.Fatalf("DoLongBody() error = %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(payload) != "complete" {
		t.Fatalf("body = %q, want complete", payload)
	}
}

func TestDoLongBodyExplicitlyDisablesStandaloneClientTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(75 * time.Millisecond)
		_, _ = io.WriteString(w, "late")
	}))
	defer server.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := WrapHTTPClient(&http.Client{
		Timeout:   20 * time.Millisecond,
		Transport: server.Client().Transport,
	})

	resp, err := DoLongBody(client, req)
	if err != nil {
		t.Fatalf("DoLongBody() before headers error = %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(payload) != "late" {
		t.Fatalf("body = %q, want late", payload)
	}
}

func TestDoLongBodyPreservesAbsoluteExecutionDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := execution.WithScope(context.Background(), 1, 50*time.Millisecond, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := WrapHTTPClient(&http.Client{
		Timeout:   10 * time.Millisecond,
		Transport: server.Client().Transport,
	})

	resp, err := DoLongBody(client, req)
	if err != nil {
		t.Fatalf("DoLongBody() before headers error = %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.ReadAll(resp.Body); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("read error = %v, want execution deadline", err)
	}
}

func TestDoLongBodyPreservesResponseIdleDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := execution.WithScope(context.Background(), 1, time.Second, 35*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := WrapHTTPClient(&http.Client{
		Timeout:   10 * time.Millisecond,
		Transport: server.Client().Transport,
	})

	resp, err := DoLongBody(client, req)
	if err != nil {
		t.Fatalf("DoLongBody() before headers error = %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.ReadAll(resp.Body); !errors.Is(err, execution.ErrStreamIdleTimeout) {
		t.Fatalf("read error = %v, want response idle timeout", err)
	}
}

func TestDoLongBodyAllowsProgressingUploadPastClientTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	ctx, cancel := execution.WithScope(context.Background(), 1, time.Second, 150*time.Millisecond)
	defer cancel()
	body := &delayedReadCloser{reader: strings.NewReader("upload-complete"), delay: 75 * time.Millisecond}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, body)
	if err != nil {
		t.Fatal(err)
	}
	client := WrapHTTPClient(&http.Client{
		Timeout:   20 * time.Millisecond,
		Transport: server.Client().Transport,
	})

	resp, err := DoLongBody(client, req)
	if err != nil {
		t.Fatalf("DoLongBody() error = %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != "upload-complete" {
		t.Fatalf("response = %q, want uploaded body", payload)
	}
}

func TestDoLongBodyCancelsUploadThatTheProviderStopsReading(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { <-release }))
	defer server.Close()
	defer close(release)

	ctx, gate := executiontest.Record(context.Background())
	ctx, cancel := execution.WithScope(ctx, 1, 10*time.Second, 50*time.Millisecond)
	defer cancel()
	endless := io.NopCloser(readerFunc(func(p []byte) (int, error) { return len(p), nil }))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, endless)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DoLongBody(wrapHTTPClient(&http.Client{}, "acme"), req); !errors.Is(err, execution.ErrStreamIdleTimeout) {
		t.Fatalf("DoLongBody() error = %v, want an idle timeout", err)
	}
	if outcome := gate.Only(t); outcome.Err == nil || outcome.Local {
		t.Fatalf("outcome = %+v, want the provider's failure", outcome)
	}
}

// An upload can be sent again over a new connection when the provider has closed the
// old one before it read anything.
func TestDoLongBodyWatchesARepeatedUpload(t *testing.T) {
	ctx, cancel := execution.WithScope(t.Context(), 1, 10*time.Second, 20*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://provider.test", strings.NewReader("content"))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		again, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		if _, err := again.Read(make([]byte, 1)); err != nil {
			return nil, err
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	if _, err := DoLongBody(client, req); !errors.Is(err, execution.ErrStreamIdleTimeout) {
		t.Errorf("error = %v, want an idle timeout", err)
	}
}

// A provider may answer before it has read the whole upload. Then the answer counts, and
// not how the provider goes on reading.
func TestDoLongBodyForgetsTheUploadWhenTheAnswerBegins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			answer, provider := io.Pipe()
			takeByte := func() { _, _ = req.Body.Read(make([]byte, 1)) }
			takeByte()
			go func() {
				time.Sleep(time.Second)
				takeByte()
				time.Sleep(time.Hour)
				_, _ = io.WriteString(provider, "answer")
				_ = provider.CloseWithError(context.Cause(req.Context()))
			}()
			return &http.Response{StatusCode: http.StatusOK, Body: answer}, nil
		})}
		resp, err := DoLongBody(client, uploadRequest(t, time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if answer, err := io.ReadAll(resp.Body); err != nil || string(answer) != "answer" {
			t.Errorf("answer = %q, %v", answer, err)
		}
		_ = resp.Body.Close()
	})
}

// The time to connect has a limit of its own.
func TestDoLongBodyWaitsForTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			time.Sleep(time.Hour)
			if err := context.Cause(req.Context()); err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: http.StatusOK, Body: req.Body}, nil
		})}
		resp, err := DoLongBody(client, uploadRequest(t, time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if answer, err := io.ReadAll(resp.Body); err != nil || string(answer) != "content" {
			t.Errorf("answer = %q, %v", answer, err)
		}
		_ = resp.Body.Close()
	})
}

// uploadRequest is part of a gateway request that gives up on a provider which does
// nothing for this time.
func uploadRequest(t *testing.T, idle time.Duration) *http.Request {
	t.Helper()
	ctx, cancel := execution.WithScope(t.Context(), 1, 24*time.Hour, idle)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://provider.test", strings.NewReader("content"))
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// The provider is not to blame when the source of an upload is slow.
func TestDoLongBodyWaitsForSlowUploadSource(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(w, r.Body)
	}))
	defer server.Close()

	ctx, cancel := execution.WithScope(context.Background(), 1, 10*time.Second, 20*time.Millisecond)
	defer cancel()
	source := &delayedReadCloser{reader: strings.NewReader("late"), delay: 80 * time.Millisecond}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, source)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := DoLongBody(WrapHTTPClient(nil), req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if payload, err := io.ReadAll(resp.Body); err != nil || string(payload) != "late" {
		t.Fatalf("response = %q, %v", payload, err)
	}
}

func TestDoLongBodyRetainsResponseHeaderTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(75 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	ctx, cancel := execution.WithScope(context.Background(), 1, time.Second, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.ResponseHeaderTimeout = 20 * time.Millisecond
	client := WrapHTTPClient(&http.Client{Timeout: 500 * time.Millisecond, Transport: base})

	resp, err := DoLongBody(client, req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("DoLongBody() unexpectedly disabled the response-header timeout")
	}
}

func TestJSONWithLongBodyUsesSplitTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(75 * time.Millisecond)
		_, _ = io.WriteString(w, `{"state":"complete"}`)
	}))
	defer server.Close()

	ctx, cancel := execution.WithScope(context.Background(), 1, time.Second, 250*time.Millisecond)
	defer cancel()
	client := New(Options{
		BaseURL:      server.URL,
		ProviderName: "Long JSON",
		ProviderSlug: "long-json",
		Retry:        RetryPolicy{MaxAttempts: 1},
		HTTPClient: &http.Client{
			Timeout:   20 * time.Millisecond,
			Transport: server.Client().Transport,
		},
	})
	var response struct {
		State string `json:"state"`
	}
	if err := client.JSON(ctx, http.MethodPost, "/", map[string]bool{"start": true}, &response, WithLongBody()); err != nil {
		t.Fatalf("JSON() error = %v", err)
	}
	if response.State != "complete" {
		t.Fatalf("state = %q, want complete", response.State)
	}
}

type delayedReadCloser struct {
	reader io.Reader
	delay  time.Duration
}

func (r *delayedReadCloser) Read(p []byte) (int, error) {
	time.Sleep(r.delay)
	return r.reader.Read(p)
}

func (*delayedReadCloser) Close() error { return nil }

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
