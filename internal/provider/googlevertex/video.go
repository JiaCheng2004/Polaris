package googlevertex

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/common/remotemedia"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/tempfile"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const maxImageBytes int64 = 20 << 20

// VideoAdapter runs video jobs. A job is a long-running operation of Vertex AI,
// and its ID is the name of that operation.
type VideoAdapter struct {
	client *Client
	model  string
	media  remotemedia.Client
}

func NewVideoAdapter(client *Client, model string, media remotemedia.Client) *VideoAdapter {
	return &VideoAdapter{client: client, model: model, media: media}
}

type videoRequest struct {
	Instances  [1]videoInstance `json:"instances"`
	Parameters videoParameters  `json:"parameters"`
}

type videoInstance struct {
	Prompt          string           `json:"prompt"`
	Image           *image           `json:"image,omitempty"`
	LastFrame       *image           `json:"lastFrame,omitempty"`
	ReferenceImages []referenceImage `json:"referenceImages,omitempty"`
}

type referenceImage struct {
	Image *image `json:"image"`
	Type  string `json:"referenceType"`
}

type image struct {
	MediaType string `json:"mimeType"`
	Content   string `json:"bytesBase64Encoded"`
}

type videoParameters struct {
	DurationSeconds int    `json:"durationSeconds,omitempty"`
	AspectRatio     string `json:"aspectRatio,omitempty"`
	Resolution      string `json:"resolution,omitempty"`
	GenerateAudio   bool   `json:"generateAudio"` // on by default
	SampleCount     int    `json:"sampleCount"`
}

func (a *VideoAdapter) Generate(ctx context.Context, req *modality.VideoRequest) (*modality.VideoJob, error) {
	instance, err := a.translate(ctx, req)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.call(ctx, "predictLongRunning", req.Model, a.model, videoRequest{
		Instances: [1]videoInstance{instance},
		Parameters: videoParameters{
			DurationSeconds: req.Duration,
			AspectRatio:     req.AspectRatio,
			Resolution:      req.Resolution,
			GenerateAudio:   req.WithAudio,
			SampleCount:     1,
		},
	}, transport.WithLongBody())
	if err != nil {
		return nil, err
	}
	var started operation
	if err := a.client.ReadJSON(resp, maxOperationBytes, &started, func() error {
		if started.Name == "" {
			return apierror.InvalidResponse("Google Vertex did not return an operation name.")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &modality.VideoJob{JobID: started.Name, Status: modality.VideoQueued, Model: core.FirstNonEmpty(req.Model, a.model)}, nil
}

func (a *VideoAdapter) translate(ctx context.Context, req *modality.VideoRequest) (videoInstance, error) {
	instance := videoInstance{Prompt: req.Prompt}
	switch {
	case len(req.ReferenceVideos) > 0:
		return instance, apierror.InvalidRequest("reference_videos_not_supported", "reference_videos", "Google Vertex does not accept reference videos.")
	case req.Audio != "":
		return instance, apierror.InvalidRequest("audio_not_supported", "audio", "Google Vertex does not accept audio for a video.")
	}
	images := remotemedia.NewImages(a.media, maxImageBytes)
	var err error
	if instance.Image, err = loadImage(ctx, images, req.FirstFrame, "first_frame"); err != nil {
		return instance, err
	}
	if instance.LastFrame, err = loadImage(ctx, images, req.LastFrame, "last_frame"); err != nil {
		return instance, err
	}
	for _, reference := range req.ReferenceImages {
		loaded, err := loadImage(ctx, images, reference, "reference_images")
		if err != nil {
			return instance, err
		}
		if loaded != nil {
			instance.ReferenceImages = append(instance.ReferenceImages, referenceImage{Image: loaded, Type: "asset"})
		}
	}
	return instance, nil
}

func (a *VideoAdapter) GetStatus(ctx context.Context, jobID string) (*modality.VideoStatus, error) {
	fetched, err := a.fetchOperation(ctx, jobID, nil)
	if err != nil {
		return nil, err
	}
	return fetched.status(), nil
}

// Cancel always fails. The API documents no way to cancel an operation of a
// model that Google publishes.
func (a *VideoAdapter) Cancel(context.Context, string) error {
	return apierror.NewError(http.StatusConflict, "conflict_error", "job_not_cancelable", "id", "This video job cannot be cancelled.")
}

func (a *VideoAdapter) Download(ctx context.Context, jobID string, _ *modality.VideoStatus) (*modality.VideoAsset, error) {
	// A video can only be delivered after all of it has been validated.
	video, err := tempfile.New()
	if err != nil {
		return nil, err
	}
	asset, err := a.downloadTo(ctx, video, jobID)
	if err != nil {
		_ = video.Close()
		return nil, err
	}
	return asset, nil
}

func (a *VideoAdapter) downloadTo(ctx context.Context, video *tempfile.File, jobID string) (*modality.VideoAsset, error) {
	buffered := bufio.NewWriterSize(video, 256<<10)
	fetched, err := a.fetchOperation(ctx, jobID, buffered)
	if err != nil {
		return nil, err
	}
	if err := buffered.Flush(); err != nil {
		return nil, err
	}
	if video.Size() == 0 {
		return nil, apierror.InvalidResponse("Google Vertex returned no video for the job.")
	}
	body := struct {
		io.Reader
		io.Closer
	}{io.NewSectionReader(video, 0, video.Size()), video}
	return &modality.VideoAsset{Body: body, ContentLength: video.Size(), ContentType: fetched.mediaType()}, nil
}

// loadImage accepts an HTTP URL, a data URI, and bare base64. It returns nil when the
// request has no such image.
func loadImage(ctx context.Context, images *remotemedia.Images, reference, field string) (*image, error) {
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return nil, nil
	}
	if remotemedia.Scheme(reference) == "" {
		reference = "data:;base64," + reference
	}
	mediaType, content, err := images.Load(ctx, reference, field)
	if err != nil {
		return nil, err
	}
	if mediaType != "image/png" && mediaType != "image/jpeg" {
		return nil, apierror.InvalidRequest("unsupported_image_format", field, "Google Vertex accepts PNG and JPEG images.")
	}
	return &image{MediaType: mediaType, Content: content}, nil
}
