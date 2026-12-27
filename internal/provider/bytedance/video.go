package bytedance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/core"
	"github.com/JiaCheng2004/Polaris/internal/provider/mediaresponse"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

const bytedanceVideoTasksPath = "/contents/generations/tasks"

type VideoAdapter struct {
	client           *Client
	model            string
	endpoint         string
	assetClient      videoAssetClient
	maxMetadataBytes int64
	maxVideoBytes    int64
}

type videoAssetClient interface {
	ValidateURL(string) error
	Get(context.Context, string) (*http.Response, error)
}

type videoTaskRequest struct {
	Model         string              `json:"model"`
	Content       []videoContentInput `json:"content"`
	Duration      int                 `json:"duration,omitempty"`
	Resolution    string              `json:"resolution,omitempty"`
	Ratio         string              `json:"ratio,omitempty"`
	GenerateAudio *bool               `json:"generate_audio,omitempty"`
}

type videoContentInput struct {
	Type     string             `json:"type"`
	Text     string             `json:"text,omitempty"`
	Role     string             `json:"role,omitempty"`
	ImageURL *videoContentImage `json:"image_url,omitempty"`
	VideoURL *videoContentMedia `json:"video_url,omitempty"`
	AudioURL *videoContentMedia `json:"audio_url,omitempty"`
}

type videoContentImage struct {
	URL string `json:"url"`
}

type videoContentMedia struct {
	URL string `json:"url"`
}

func NewVideoAdapter(client *Client, model string, endpoint string) *VideoAdapter {
	return &VideoAdapter{
		client:      client,
		model:       model,
		endpoint:    endpoint,
		assetClient: newBytedanceAssetClient(client, endpoint),
	}
}

func (a *VideoAdapter) Generate(ctx context.Context, req *modality.VideoRequest) (*modality.VideoJob, error) {
	payload := videoTaskRequest{
		Model:      providerVideoModelName(req.Model, a.model),
		Content:    buildVideoContent(req),
		Duration:   req.Duration,
		Resolution: req.Resolution,
		Ratio:      req.AspectRatio,
	}
	if req.WithAudio {
		payload.GenerateAudio = &req.WithAudio
	}

	raw, err := a.requestJSONValidate(ctx, http.MethodPost, bytedanceVideoTasksPath, payload, func(raw map[string]any) error {
		if firstPopulatedString(raw, "id", "task_id", "taskId", "data.id", "data.task_id") == "" {
			return apierror.InvalidResponse("ByteDance did not return a video task id.")
		}
		if rawStatus := firstPopulatedString(raw, "status", "state", "data.status", "data.state"); rawStatus != "" {
			status := normalizeVideoTaskState(rawStatus)
			switch status {
			case "queued", "processing", "completed", "failed":
			default:
				return apierror.InvalidResponse("ByteDance returned a video job with an invalid status.")
			}
			if status == "completed" && normalizeVideoResult(firstPopulatedMap(raw, "content", "result", "output", "data.content", "data.result", "data.output")) == nil {
				return apierror.InvalidResponse("ByteDance returned a completed video job without a result.")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	jobID := firstPopulatedString(raw, "id", "task_id", "taskId", "data.id", "data.task_id")
	status := normalizeVideoTaskState(firstPopulatedString(raw, "status", "state", "data.status", "data.state"))
	if status == "" {
		status = "queued"
	}

	return &modality.VideoJob{
		JobID:         jobID,
		Status:        status,
		EstimatedTime: int(math.Round(firstPopulatedFloat(raw, "estimated_time", "eta", "data.estimated_time", "data.eta"))),
		Model:         req.Model,
	}, nil
}

func (a *VideoAdapter) GetStatus(ctx context.Context, jobID string) (*modality.VideoStatus, error) {
	raw, err := a.requestJSONValidate(ctx, http.MethodGet, bytedanceVideoTasksPath+"/"+url.PathEscape(jobID), nil, func(raw map[string]any) error {
		rawStatus := firstPopulatedString(raw, "status", "state", "data.status", "data.state")
		status := normalizeVideoTaskState(rawStatus)
		switch status {
		case "queued", "processing", "completed", "failed":
		default:
			return apierror.InvalidResponse("ByteDance returned a video job with an invalid status.")
		}
		if status == "completed" {
			resultContent := firstPopulatedMap(raw, "content", "result", "output", "data.content", "data.result", "data.output")
			if normalizeVideoResult(resultContent) == nil {
				return apierror.InvalidResponse("ByteDance returned a completed video job without a result.")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	status := normalizeVideoTaskState(firstPopulatedString(raw, "status", "state", "data.status", "data.state"))
	if status == "" {
		status = "queued"
	}

	resultContent := firstPopulatedMap(raw, "content", "result", "output", "data.content", "data.result", "data.output")
	result := normalizeVideoResult(resultContent)
	videoErr := normalizeVideoError(raw)

	if status == "failed" && videoErr == nil {
		videoErr = &modality.VideoError{
			Type:    "provider_error",
			Code:    "video_generation_failed",
			Message: "ByteDance video generation failed.",
		}
	}

	return &modality.VideoStatus{
		JobID:       jobID,
		Status:      status,
		Progress:    normalizeVideoProgress(firstPopulatedFloat(raw, "progress", "percent", "data.progress", "data.percent")),
		Result:      result,
		Error:       videoErr,
		CreatedAt:   int64(math.Round(firstPopulatedFloat(raw, "created_at", "created", "data.created_at", "data.created"))),
		CompletedAt: int64(math.Round(firstPopulatedFloat(raw, "completed_at", "finished_at", "data.completed_at", "data.finished_at"))),
		ExpiresAt:   int64(math.Round(firstPopulatedFloat(raw, "expires_at", "data.expires_at"))),
	}, nil
}

func (a *VideoAdapter) Cancel(ctx context.Context, jobID string) error {
	resp, err := a.request(ctx, http.MethodDelete, bytedanceVideoTasksPath+"/"+url.PathEscape(jobID), nil)
	if err != nil {
		return err
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted, http.StatusNoContent:
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	case http.StatusNotFound:
		return apierror.NewError(http.StatusNotFound, "invalid_request_error", "job_not_found", "id", "Video job was not found.")
	case http.StatusConflict:
		return apierror.NewError(http.StatusConflict, "conflict_error", "job_immutable", "id", "Completed or failed video jobs cannot be cancelled.")
	default:
		return a.client.core.ResponseError(resp)
	}
}

func (a *VideoAdapter) Download(ctx context.Context, jobID string, status *modality.VideoStatus) (*modality.VideoAsset, error) {
	if status == nil || status.Result == nil || strings.TrimSpace(status.Result.VideoURL) == "" {
		return nil, apierror.InvalidResponse("ByteDance did not return a downloadable video URL.")
	}
	assetURL := strings.TrimSpace(status.Result.VideoURL)
	if a.assetClient == nil || a.assetClient.ValidateURL(assetURL) != nil {
		return nil, invalidBytedanceAssetURL()
	}

	// The asset request is intentionally credential-free. An operator-configured
	// provider origin uses its trusted transport with redirects disabled; every
	// other provider-authored URL uses redirect revalidation and public-IP-pinned
	// DNS resolution.
	resp, err := a.assetClient.Get(ctx, assetURL)
	if err != nil {
		if transport.IsUnsafeURL(err) {
			return nil, invalidBytedanceAssetURL()
		}
		return nil, translateTransportError(err, "ByteDance")
	}
	bodyOwned := false
	defer func() {
		if !bodyOwned {
			_ = resp.Body.Close()
		}
	}()

	if resp.StatusCode == http.StatusGone {
		return nil, apierror.NewError(http.StatusGone, "invalid_request_error", "asset_expired", "id", "Video asset has expired.")
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, apierror.NewError(http.StatusBadGateway, "provider_error", "provider_download_failed", "", "ByteDance video download failed.")
	}
	fallbackContentType := core.FirstNonEmpty(status.Result.ContentType, "video/mp4")
	stream, err := mediaresponse.PrepareVideoStream(
		resp,
		mediaresponse.EffectiveLimit(a.maxVideoBytes, mediaresponse.DefaultVideoBytes),
		"ByteDance",
		fallbackContentType,
	)
	bodyOwned = true
	if err != nil {
		return nil, err
	}
	return &modality.VideoAsset{
		Body:          stream.Body,
		ContentLength: stream.ContentLength,
		ContentType:   stream.ContentType,
	}, nil
}

func (a *VideoAdapter) requestJSONValidate(ctx context.Context, method string, path string, body any, validate func(map[string]any) error) (map[string]any, error) {
	resp, err := a.request(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusNotFound {
		return nil, apierror.NewError(http.StatusNotFound, "invalid_request_error", "job_not_found", "id", "Video job was not found.")
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, a.client.core.ResponseError(resp)
	}
	if err := mediaresponse.ValidateContentType(resp.Header.Get("Content-Type"), "ByteDance", "video metadata response", "application/json", "text/json"); err != nil {
		transport.MarkProviderResponseFailure(resp.Body, err)
		return nil, err
	}

	bodyBytes, err := mediaresponse.ReadAll(
		resp.Body,
		resp.ContentLength,
		mediaresponse.EffectiveLimit(a.maxMetadataBytes, mediaresponse.DefaultMetadataBytes),
		"ByteDance",
		"video metadata response",
	)
	if err != nil {
		return nil, err
	}

	var raw map[string]any
	decoder := json.NewDecoder(bytes.NewReader(bodyBytes))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		responseErr := apierror.InvalidResponse("ByteDance returned an invalid JSON response.")
		transport.MarkProviderResponseFailure(resp.Body, responseErr)
		return nil, responseErr
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		responseErr := apierror.InvalidResponse("ByteDance returned an invalid JSON response.")
		transport.MarkProviderResponseFailure(resp.Body, responseErr)
		return nil, responseErr
	}
	if err := transport.ValidateResponse(resp.Body, func() error {
		if validate == nil {
			return nil
		}
		return validate(raw)
	}); err != nil {
		return nil, err
	}
	return raw, nil
}

func (a *VideoAdapter) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal bytedance video request: %w", err)
		}
	}
	contentType := ""
	if payload != nil {
		contentType = "application/json"
	}
	return a.client.core.Do(ctx, transport.Request{
		Method:      method,
		Path:        joinURL(a.client.resolveBaseURL(a.endpoint), path),
		Body:        payload,
		ContentType: contentType,
		Accept:      "application/json",
	})
}

func invalidBytedanceAssetURL() error {
	return apierror.NewError(
		http.StatusBadGateway,
		"provider_error",
		"provider_asset_url_invalid",
		"",
		"ByteDance returned an unsafe or invalid video asset URL.",
	)
}

func buildVideoContent(req *modality.VideoRequest) []videoContentInput {
	content := []videoContentInput{{
		Type: "text",
		Text: req.Prompt,
	}}

	if normalized := normalizeSingleReference(req.FirstFrame); normalized != "" {
		content = append(content, videoContentInput{
			Type: "image_url",
			Role: "first_frame",
			ImageURL: &videoContentImage{
				URL: normalized,
			},
		})
	}

	if normalized := normalizeSingleReference(req.LastFrame); normalized != "" {
		content = append(content, videoContentInput{
			Type: "image_url",
			Role: "last_frame",
			ImageURL: &videoContentImage{
				URL: normalized,
			},
		})
	}

	for _, image := range normalizeReferenceImages(req.ReferenceImages) {
		content = append(content, videoContentInput{
			Type: "image_url",
			Role: "reference_image",
			ImageURL: &videoContentImage{
				URL: image,
			},
		})
	}

	for _, video := range normalizeReferenceVideos(req.ReferenceVideos) {
		content = append(content, videoContentInput{
			Type: "video_url",
			Role: "reference_video",
			VideoURL: &videoContentMedia{
				URL: video,
			},
		})
	}

	if normalized := normalizeAudioReference(req.Audio); normalized != "" {
		content = append(content, videoContentInput{
			Type: "audio_url",
			Role: "reference_audio",
			AudioURL: &videoContentMedia{
				URL: normalized,
			},
		})
	}

	return content
}

func normalizeSingleReference(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return normalizeReferenceImages([]string{value})[0]
}

func normalizeReferenceVideos(values []string) []string {
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		normalized = append(normalized, value)
	}
	return normalized
}

func normalizeAudioReference(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if isStructuredMediaReference(value) {
		return value
	}
	return "data:audio/wav;base64," + value
}

func isStructuredMediaReference(value string) bool {
	return strings.HasPrefix(value, "http://") ||
		strings.HasPrefix(value, "https://") ||
		strings.HasPrefix(value, "data:") ||
		strings.HasPrefix(value, "asset://")
}

func normalizeVideoTaskState(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "queued", "submitted", "pending", "created":
		return modality.VideoQueued
	case "succeeded", "success", "completed", "done":
		return modality.VideoCompleted
	case "failed", "error", "expired", "cancelled", "canceled":
		return modality.VideoFailed
	default:
		return modality.VideoProcessing
	}
}

func normalizeVideoProgress(value float64) float64 {
	if value <= 0 {
		return 0
	}
	if value > 1 {
		value /= 100
	}
	if value > 1 {
		return 1
	}
	return value
}

func normalizeVideoResult(raw map[string]any) *modality.VideoResult {
	if len(raw) == 0 {
		return nil
	}
	videoURL := firstPopulatedString(raw, "video_url", "url", "videoUrl")
	audioURL := firstPopulatedString(raw, "audio_url", "audioUrl")
	if strings.TrimSpace(videoURL) == "" && strings.TrimSpace(audioURL) == "" {
		return nil
	}
	return &modality.VideoResult{
		VideoURL:    videoURL,
		AudioURL:    audioURL,
		ContentType: core.FirstNonEmpty(firstPopulatedString(raw, "mime_type", "content_type"), "video/mp4"),
		Duration:    int(math.Round(firstPopulatedFloat(raw, "duration", "duration_seconds"))),
		Width:       int(math.Round(firstPopulatedFloat(raw, "width"))),
		Height:      int(math.Round(firstPopulatedFloat(raw, "height"))),
	}
}

func normalizeVideoError(raw map[string]any) *modality.VideoError {
	errorMap := firstPopulatedMap(raw, "error", "data.error")
	if len(errorMap) == 0 {
		status := strings.ToLower(strings.TrimSpace(firstPopulatedString(raw, "status", "state", "data.status", "data.state")))
		if status == "cancelled" || status == "canceled" {
			return &modality.VideoError{
				Type:    "invalid_request_error",
				Code:    "job_cancelled",
				Message: "Video job was cancelled.",
			}
		}
		return nil
	}

	return &modality.VideoError{
		Type:    core.FirstNonEmpty(firstPopulatedString(errorMap, "type"), "provider_error"),
		Code:    firstPopulatedString(errorMap, "code"),
		Message: core.FirstNonEmpty(firstPopulatedString(errorMap, "message"), "ByteDance video generation failed."),
	}
}

func firstPopulatedString(raw map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := lookupPath(raw, key); ok {
			if typed, ok := value.(string); ok && strings.TrimSpace(typed) != "" {
				return typed
			}
		}
	}
	return ""
}

func firstPopulatedFloat(raw map[string]any, keys ...string) float64 {
	for _, key := range keys {
		if value, ok := lookupPath(raw, key); ok {
			switch typed := value.(type) {
			case float64:
				return typed
			case json.Number:
				if parsed, err := typed.Float64(); err == nil {
					return parsed
				}
			}
		}
	}
	return 0
}

func firstPopulatedMap(raw map[string]any, keys ...string) map[string]any {
	for _, key := range keys {
		if value, ok := lookupPath(raw, key); ok {
			if typed, ok := value.(map[string]any); ok {
				return typed
			}
		}
	}
	return nil
}

func lookupPath(raw map[string]any, key string) (any, bool) {
	current := any(raw)
	for part := range strings.SplitSeq(key, ".") {
		asMap, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = asMap[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}
