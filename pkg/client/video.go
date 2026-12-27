package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
)

// VideoGenerationRequest says what the video should show. It can go on from
// FirstFrame, up to LastFrame, or follow references, but not both. Images,
// videos, and recordings are given by their address or as data URIs.
type VideoGenerationRequest struct {
	Model           string          `json:"model"`
	Routing         *RoutingOptions `json:"routing,omitempty"`
	Prompt          string          `json:"prompt"`
	Duration        int             `json:"duration"`               // in seconds
	AspectRatio     string          `json:"aspect_ratio,omitempty"` // such as 16:9
	Resolution      string          `json:"resolution,omitempty"`   // such as 1080p
	FirstFrame      string          `json:"first_frame,omitempty"`
	LastFrame       string          `json:"last_frame,omitempty"`
	ReferenceImages []string        `json:"reference_images,omitempty"`
	ReferenceVideos []string        `json:"reference_videos,omitempty"`
	Audio           string          `json:"audio,omitempty"`      // a recording for the video
	WithAudio       bool            `json:"with_audio,omitempty"` // whether the model adds sound
}

// VideoJob is a job that was submitted.
type VideoJob struct {
	JobID         string `json:"job_id"`                   // identifies the job for seven days
	Status        string `json:"status"`                   // see [VideoStatus]
	EstimatedTime int    `json:"estimated_time,omitempty"` // in seconds
	Model         string `json:"model,omitempty"`
}

// VideoStatus is what is known about a job.
type VideoStatus struct {
	JobID string `json:"job_id"`
	// Status is queued, processing, completed, failed, canceled, or indeterminate.
	// The last four are final. With indeterminate, nobody knows whether the provider
	// accepted the job.
	Status      string       `json:"status"`
	Progress    float64      `json:"progress,omitempty"` // from 0 to 1
	Result      *VideoResult `json:"result,omitempty"`
	Error       *VideoError  `json:"error,omitempty"`
	CreatedAt   int64        `json:"created_at,omitempty"`
	CompletedAt int64        `json:"completed_at,omitempty"`
	ExpiresAt   int64        `json:"expires_at,omitempty"` // when the provider deletes the video
}

// VideoResult is the video of a completed job.
type VideoResult struct {
	VideoURL    string `json:"video_url,omitempty"`
	AudioURL    string `json:"audio_url,omitempty"`
	DownloadURL string `json:"download_url,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Duration    int    `json:"duration,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
}

// VideoError says why there is no video.
type VideoError struct {
	Type    string `json:"type,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// VideoAsset is a video in memory.
type VideoAsset struct {
	Data        []byte
	ContentType string
}

// VideoContentStream is an exclusively owned generated-video response. The
// caller must close Body. Reads remain bound to the context passed to
// OpenVideoGenerationContent, and ContentLength is -1 when it was not declared.
type VideoContentStream struct {
	Body          io.ReadCloser
	ContentType   string
	ContentLength int64
}

// VideoGenerationOptions configures durable video submission.
type VideoGenerationOptions struct {
	// IdempotencyKey makes a repeated submission return the original job instead
	// of starting a second provider operation. If it is empty, the client creates
	// a key and reports it in the error of a failed submission.
	IdempotencyKey string
}

// CreateVideoGeneration submits a video job with a new idempotency key.
func (c *Client) CreateVideoGeneration(ctx context.Context, req *VideoGenerationRequest) (*VideoJob, error) {
	return c.CreateVideoGenerationWithOptions(ctx, req, nil)
}

// CreateVideoGenerationWithOptions submits a video job with explicit
// idempotency options.
func (c *Client) CreateVideoGenerationWithOptions(ctx context.Context, req *VideoGenerationRequest, options *VideoGenerationOptions) (*VideoJob, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}
	if req.Duration <= 0 {
		return nil, fmt.Errorf("duration must be greater than zero")
	}
	key := ""
	if options != nil {
		key = options.IdempotencyKey
	}
	var job VideoJob
	if err := c.createJSON(ctx, "/v1/videos", key, req, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

// GetVideoGeneration retrieves the video generation.
func (c *Client) GetVideoGeneration(ctx context.Context, jobID string) (*VideoStatus, error) {
	path, err := resourcePath("/v1/videos/", "jobID", jobID)
	if err != nil {
		return nil, err
	}
	var status VideoStatus
	if err := c.doJSON(ctx, http.MethodGet, path, nil, nil, &status); err != nil {
		return nil, err
	}
	return &status, nil
}

// CancelVideoGeneration cancels an in-flight video generation job.
func (c *Client) CancelVideoGeneration(ctx context.Context, jobID string) error {
	path, err := resourcePath("/v1/videos/", "jobID", jobID)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil, nil)
}

// GetVideoGenerationContent retrieves and buffers video generation content.
// The response is bounded by WithMaxResponseBytes. Applications that write to
// disk, object storage, or another network stream should use
// OpenVideoGenerationContent to avoid allocating the complete video.
func (c *Client) GetVideoGenerationContent(ctx context.Context, jobID string) (*VideoAsset, error) {
	resp, contentType, err := c.openVideo(ctx, jobID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := readBody(resp, c.maxResponseBytes)
	if err != nil {
		return nil, responseError(resp, fmt.Errorf("read video response: %w", err))
	}
	return &VideoAsset{Data: data, ContentType: contentType}, nil
}

// OpenVideoGenerationContent opens a bounded, single-use video body without
// buffering it. The caller must close Body. The timeout covers only the wait for
// the first byte; ctx limits the transfer.
func (c *Client) OpenVideoGenerationContent(ctx context.Context, jobID string) (*VideoContentStream, error) {
	resp, contentType, err := c.openVideo(ctx, jobID)
	if err != nil {
		return nil, err
	}
	return &VideoContentStream{
		Body:          limitedVideoBody{http.MaxBytesReader(nil, resp.Body, c.maxResponseBytes)},
		ContentType:   contentType,
		ContentLength: resp.ContentLength,
	}, nil
}

func (c *Client) openVideo(ctx context.Context, jobID string) (resp *http.Response, contentType string, err error) {
	path, err := resourcePath("/v1/videos/", "jobID", jobID)
	if err != nil {
		return nil, "", err
	}
	resp, err = c.open(ctx, call{
		method: http.MethodGet, url: c.endpoint(path+"/content", nil), accept: "video/*, application/octet-stream",
	})
	if err != nil {
		return nil, "", err
	}
	if contentType, err = c.checkVideoContent(resp); err != nil {
		_ = resp.Body.Close()
		return nil, "", responseError(resp, err)
	}
	return resp, contentType, nil
}

func (c *Client) checkVideoContent(resp *http.Response) (contentType string, err error) {
	switch {
	case resp.ContentLength == 0:
		return "", fmt.Errorf("video response body is empty")
	case resp.ContentLength > c.maxResponseBytes:
		return "", fmt.Errorf("video response body exceeds %d bytes", c.maxResponseBytes)
	default:
		return normalizeVideoContentType(resp.Header.Get("Content-Type"))
	}
}

func normalizeVideoContentType(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "application/octet-stream", nil
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return "", fmt.Errorf("invalid video response Content-Type %q", raw)
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if !strings.HasPrefix(mediaType, "video/") && mediaType != "application/octet-stream" && mediaType != "binary/octet-stream" {
		return "", fmt.Errorf("unexpected video response Content-Type %q", raw)
	}
	return mediaType, nil
}

// limitedVideoBody reads from an [http.MaxBytesReader], whose own message speaks
// of a request.
type limitedVideoBody struct{ io.ReadCloser }

func (b limitedVideoBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if tooLarge, ok := errors.AsType[*http.MaxBytesError](err); ok {
		err = fmt.Errorf("video response body exceeds %d bytes", tooLarge.Limit)
	}
	return n, err
}
