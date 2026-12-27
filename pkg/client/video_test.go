package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCreateVideoGeneration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/videos" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var payload VideoGenerationRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if payload.LastFrame != "https://example.com/end.png" || len(payload.ReferenceVideos) != 1 || payload.Audio != "asset://audio_123" {
			t.Fatalf("unexpected payload %#v", payload)
		}
		if got := r.Header.Get("Idempotency-Key"); got != "video-attempt-1" {
			t.Fatalf("unexpected idempotency key %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"job_id":"vid_123","status":"queued","estimated_time":12,"model":"bytedance/seedance-2.0"}`))
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, WithAPIKey("secret"))
	job, err := client.CreateVideoGenerationWithOptions(context.Background(), &VideoGenerationRequest{
		Model:      "default-video",
		Prompt:     "A cinematic skyline",
		Duration:   8,
		Resolution: "720p",
		WithAudio:  true,
		FirstFrame: "https://example.com/frame.png",
		LastFrame:  "https://example.com/end.png",
		ReferenceVideos: []string{
			"asset://video_123",
		},
		Audio: "asset://audio_123",
	}, &VideoGenerationOptions{IdempotencyKey: "video-attempt-1"})
	if err != nil {
		t.Fatalf("CreateVideoGeneration() error = %v", err)
	}
	if job.JobID != "vid_123" || job.Status != "queued" || job.Model != "bytedance/seedance-2.0" {
		t.Fatalf("unexpected job %#v", job)
	}
}

func TestOpenVideoGenerationContentTransfersBodyOwnership(t *testing.T) {
	requestCanceled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4; profile=test")
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(requestCanceled)
	}))
	defer server.Close()
	client := newTestClient(t, server.URL)
	stream, err := client.OpenVideoGenerationContent(context.Background(), "vid_stream")
	if err != nil {
		t.Fatalf("OpenVideoGenerationContent() error = %v", err)
	}
	if stream.ContentType != "video/mp4" || stream.ContentLength != 1024 {
		t.Fatalf("stream metadata = %#v", stream)
	}
	if err := stream.Body.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	select {
	case <-requestCanceled:
	case <-time.After(10 * time.Second):
		t.Fatal("closing the owned body did not cancel the HTTP response")
	}
}

func TestOpenVideoGenerationContentHonorsCancellationAndLateBound(t *testing.T) {
	t.Run("cancellation", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-r.Context().Done():
					return
				case <-ticker.C:
					if _, err := w.Write([]byte{1}); err != nil {
						return
					}
					w.(http.Flusher).Flush()
				}
			}
		}))
		defer server.Close()
		client := newTestClient(t, server.URL)
		ctx, cancel := context.WithCancel(context.Background())
		stream, err := client.OpenVideoGenerationContent(ctx, "vid_cancel")
		if err != nil {
			t.Fatalf("OpenVideoGenerationContent() error = %v", err)
		}
		cancel()
		_, err = io.ReadAll(stream.Body)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("ReadAll() error = %T %v, want context cancellation", err, err)
		}
		_ = stream.Body.Close()
	})

	t.Run("unknown length exceeds bound", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			_, _ = w.Write(make([]byte, 33))
		}))
		defer server.Close()
		client := newTestClient(t, server.URL, WithMaxResponseBytes(32))
		stream, err := client.OpenVideoGenerationContent(context.Background(), "vid_bound")
		if err != nil {
			t.Fatalf("OpenVideoGenerationContent() error = %v", err)
		}
		_, err = io.ReadAll(stream.Body)
		if err == nil || !strings.Contains(err.Error(), "exceeds 32 bytes") {
			t.Fatalf("ReadAll() error = %v", err)
		}
		_ = stream.Body.Close()
	})
}

func TestBrokenVideoDownload(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", "10")
		w.Header().Set("X-Request-Id", "request-1")
		_, _ = w.Write([]byte("half"))
	}))
	defer server.Close()
	_, err := newTestClient(t, server.URL).GetVideoGenerationContent(t.Context(), "vid_1")
	failure, ok := errors.AsType[*RequestError](err)
	if !ok || failure.RequestID != "request-1" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("GetVideoGenerationContent() error = %#v", err)
	}
}

func TestCreateVideoGenerationRejectsInvalidIdempotencyKey(t *testing.T) {
	client := newTestClient(t, "https://gateway.invalid")
	request := &VideoGenerationRequest{Model: "default-video", Prompt: "ocean", Duration: 5}
	for _, key := range []string{"   ", string(make([]byte, 256))} {
		if _, err := client.CreateVideoGenerationWithOptions(context.Background(), request, &VideoGenerationOptions{IdempotencyKey: key}); err == nil || !strings.Contains(err.Error(), "idempotency key") {
			t.Fatalf("CreateVideoGenerationWithOptions(key length %d) error = %v", len(key), err)
		}
	}
}

func TestCreateVideoGenerationRejectsMissingDuration(t *testing.T) {
	client := newTestClient(t, "https://gateway.invalid")
	request := &VideoGenerationRequest{Model: "default-video", Prompt: "ocean"}
	if _, err := client.CreateVideoGenerationWithOptions(context.Background(), request, nil); err == nil {
		t.Fatal("CreateVideoGenerationWithOptions() unexpectedly accepted a missing duration")
	}
}

func TestGetAndCancelVideoGeneration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/videos/vid_123":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"job_id":"vid_123","status":"completed","progress":1,"created_at":1712697600,"completed_at":1712697612,"result":{"video_url":"https://cdn.example.com/video.mp4","download_url":"http://gateway/v1/videos/vid_123/content","content_type":"video/mp4"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/videos/vid_123/content":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("video-bytes"))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/videos/vid_123":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL, WithAPIKey("secret"))

	status, err := client.GetVideoGeneration(context.Background(), "vid_123")
	if err != nil {
		t.Fatalf("GetVideoGeneration() error = %v", err)
	}
	if status.Status != "completed" || status.Result == nil || status.Result.VideoURL == "" || status.Result.DownloadURL == "" || status.CreatedAt == 0 || status.CompletedAt == 0 {
		t.Fatalf("unexpected status %#v", status)
	}

	asset, err := client.GetVideoGenerationContent(context.Background(), "vid_123")
	if err != nil {
		t.Fatalf("GetVideoGenerationContent() error = %v", err)
	}
	if string(asset.Data) != "video-bytes" || asset.ContentType != "video/mp4" {
		t.Fatalf("unexpected video asset %#v", asset)
	}

	if err := client.CancelVideoGeneration(context.Background(), "vid_123"); err != nil {
		t.Fatalf("CancelVideoGeneration() error = %v", err)
	}
}
