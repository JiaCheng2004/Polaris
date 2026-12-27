package replicate

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/provider/mediaresponse"
)

// Replicate deletes what a prediction produced after this time.
const outputLifetime = time.Hour

// VideoAdapter runs video jobs. A job is a prediction of an official model:
// others can only be run by their version, which this adapter does not support.
type VideoAdapter struct {
	client *Client
	model  string
	schema inputSchema
}

func NewVideoAdapter(client *Client, model string) *VideoAdapter {
	return &VideoAdapter{client: client, model: model}
}

func (a *VideoAdapter) Generate(ctx context.Context, req *modality.VideoRequest) (*modality.VideoJob, error) {
	owner, name, valid := strings.Cut(core.ProviderModelName(req.Model, a.model), "/")
	if !valid || owner == "" || name == "" || strings.Contains(name, "/") {
		return nil, apierror.NewError(http.StatusBadGateway, "provider_error", "provider_misconfigured", "model", "The gateway's name for this model is not one that Replicate uses.")
	}
	modelPath := "/models/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
	declared, err := a.schema.load(ctx, a.client, modelPath)
	if err != nil {
		return nil, err
	}
	input, err := buildInput(req, declared)
	if err != nil {
		return nil, err
	}
	var created prediction
	if err := a.client.JSONValidate(ctx, http.MethodPost, modelPath+"/predictions", map[string]any{"input": input}, &created, func() error {
		if created.ID == "" {
			return apierror.InvalidResponse("Replicate did not return a prediction ID.")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &modality.VideoJob{JobID: created.ID, Status: created.status().Status, Model: core.FirstNonEmpty(req.Model, a.model)}, nil
}

func (a *VideoAdapter) GetStatus(ctx context.Context, jobID string) (*modality.VideoStatus, error) {
	current, err := a.exchange(ctx, http.MethodGet, jobID, "")
	if err != nil {
		return nil, err
	}
	return current.status(), nil
}

func (a *VideoAdapter) Cancel(ctx context.Context, jobID string) error {
	current, err := a.exchange(ctx, http.MethodPost, jobID, "/cancel")
	if err != nil {
		return err
	}
	if current.Status == "succeeded" || current.Status == "failed" {
		return apierror.NewError(http.StatusConflict, "conflict_error", "job_immutable", "id", "Completed or failed video jobs cannot be cancelled.")
	}
	return nil
}

func (a *VideoAdapter) exchange(ctx context.Context, method, jobID, action string) (*prediction, error) {
	resp, err := a.client.Send(ctx, method, "/predictions/"+url.PathEscape(jobID)+action, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, apierror.NewError(http.StatusNotFound, "invalid_request_error", "job_not_found", "id", "Video job was not found.")
	}
	current := new(prediction)
	return current, a.client.ReadJSON(resp, mediaresponse.DefaultMetadataBytes, current, func() error {
		if current.ID != jobID {
			return apierror.InvalidResponse("Replicate returned another prediction than requested.")
		}
		return nil
	})
}

func (a *VideoAdapter) Download(ctx context.Context, _ string, status *modality.VideoStatus) (*modality.VideoAsset, error) {
	expired := apierror.NewError(http.StatusGone, "invalid_request_error", "asset_expired", "id", "Video asset has expired.")
	if status == nil || status.Result == nil {
		return nil, expired
	}
	resp, err := a.client.openFile(ctx, status.Result.VideoURL)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
			return nil, expired
		}
		return nil, a.client.ResponseError(resp)
	}
	video, err := mediaresponse.PrepareVideoStream(resp, modality.MaxVideoAssetBytes, providerName, status.Result.ContentType)
	if err != nil {
		return nil, err
	}
	return &modality.VideoAsset{Body: video.Body, ContentLength: video.ContentLength, ContentType: video.ContentType}, nil
}

type prediction struct {
	ID          string    `json:"id"`
	Status      string    `json:"status"`
	Output      any       `json:"output"`
	DataRemoved bool      `json:"data_removed"`
	Error       any       `json:"error"`
	CreatedAt   time.Time `json:"created_at"`
	CompletedAt time.Time `json:"completed_at"`
}

func (p *prediction) status() *modality.VideoStatus {
	// A state that this code does not know may not be a final one.
	status := &modality.VideoStatus{JobID: p.ID, Status: modality.VideoProcessing, CreatedAt: unix(p.CreatedAt), CompletedAt: unix(p.CompletedAt)}
	fail := func(code, message string) *modality.VideoStatus {
		status.Status = modality.VideoFailed
		status.Error = &modality.VideoError{Type: "provider_error", Code: code, Message: message}
		return status
	}
	switch p.Status {
	case "starting":
		status.Status = modality.VideoQueued
	case "succeeded":
		location := fileURL(p.Output)
		if location == "" && !p.DataRemoved {
			return fail("video_generation_failed", "The model finished without a video.")
		}
		status.Status = modality.VideoCompleted
		if location != "" {
			status.Result = &modality.VideoResult{VideoURL: location, ContentType: mediaType(location)}
		}
		if !p.CompletedAt.IsZero() {
			status.ExpiresAt = p.CompletedAt.Add(outputLifetime).Unix()
		}
	case "failed":
		message, _ := p.Error.(string)
		return fail("video_generation_failed", core.FirstNonEmpty(message, "The model failed to generate the video."))
	case "aborted":
		return fail("deadline_exceeded", "The job did not start in time.")
	case "canceled":
		status.Status = modality.VideoCanceled
	}
	return status
}

// fileURL finds the address of the output file. Most models return just that,
// some a list or an object.
func fileURL(output any) string {
	switch value := output.(type) {
	case string:
		if strings.HasPrefix(value, "https://") {
			return value
		}
	case []any:
		for _, element := range value {
			if location := fileURL(element); location != "" {
				return location
			}
		}
	case map[string]any:
		for _, name := range []string{"video", "url", "output"} {
			if location := fileURL(value[name]); location != "" {
				return location
			}
		}
	}
	return ""
}

func mediaType(location string) string {
	if parsed, err := url.Parse(location); err == nil {
		switch strings.ToLower(path.Ext(parsed.Path)) {
		case ".webm":
			return "video/webm"
		case ".mov":
			return "video/quicktime"
		}
	}
	return "video/mp4"
}

func unix(moment time.Time) int64 {
	if moment.IsZero() {
		return 0
	}
	return moment.Unix()
}
