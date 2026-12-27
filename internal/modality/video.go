package modality

import (
	"context"
	"io"
)

// MaxVideoAssetBytes is the public gateway ceiling for one generated video.
// Adapters may enforce a smaller provider-specific limit, but must never return
// an asset larger than this boundary.
const MaxVideoAssetBytes int64 = 512 << 20

type VideoAdapter interface {
	Generate(ctx context.Context, req *VideoRequest) (*VideoJob, error)
	GetStatus(ctx context.Context, jobID string) (*VideoStatus, error)
	Cancel(ctx context.Context, jobID string) error
	// Download returns the video of a completed job. The status is the one that
	// GetStatus has just returned.
	Download(ctx context.Context, jobID string, status *VideoStatus) (*VideoAsset, error)
}

// The states of a video job. Adapters translate those of their provider.
const (
	VideoQueued        = "queued"
	VideoProcessing    = "processing"
	VideoCompleted     = "completed"
	VideoFailed        = "failed"
	VideoCanceled      = "canceled"
	VideoIndeterminate = "indeterminate" // it is not known whether the provider accepted the job
)

type VideoRequest struct {
	Model           string          `json:"model"`
	Routing         *RoutingOptions `json:"routing,omitempty"`
	Prompt          string          `json:"prompt"`
	Duration        int             `json:"duration,omitempty"`
	AspectRatio     string          `json:"aspect_ratio,omitempty"`
	Resolution      string          `json:"resolution,omitempty"`
	FirstFrame      string          `json:"first_frame,omitempty"`
	ReferenceImages []string        `json:"reference_images,omitempty"`
	WithAudio       bool            `json:"with_audio,omitempty"`

	LastFrame       string   `json:"last_frame,omitempty"`
	ReferenceVideos []string `json:"reference_videos,omitempty"`
	Audio           string   `json:"audio,omitempty"`
}

type VideoJob struct {
	JobID         string `json:"job_id"`
	Status        string `json:"status"`
	EstimatedTime int    `json:"estimated_time,omitempty"`
	Model         string `json:"model,omitempty"`
}

type VideoStatus struct {
	JobID       string       `json:"job_id"`
	Status      string       `json:"status"`
	Progress    float64      `json:"progress,omitempty"`
	Result      *VideoResult `json:"result,omitempty"`
	Error       *VideoError  `json:"error,omitempty"`
	CreatedAt   int64        `json:"created_at,omitempty"`
	CompletedAt int64        `json:"completed_at,omitempty"`
	ExpiresAt   int64        `json:"expires_at,omitempty"`
}

type VideoResult struct {
	VideoURL    string `json:"video_url,omitempty"`
	AudioURL    string `json:"audio_url,omitempty"`
	DownloadURL string `json:"download_url,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Duration    int    `json:"duration,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
}

type VideoError struct {
	Type    string `json:"type,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

type VideoAsset struct {
	// Body is an exclusively owned, single-use stream. A successful Download
	// transfers Close ownership to its caller; failed Downloads close all
	// provider and temporary resources before returning.
	Body io.ReadCloser
	// ContentLength is the validated number of bytes, or -1 when the upstream
	// framing did not declare a trustworthy length.
	ContentLength int64
	ContentType   string
}
