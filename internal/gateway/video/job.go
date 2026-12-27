package video

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/durable/jobs"
	"github.com/JiaCheng2004/Polaris/internal/gateway/capability"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
)

const (
	idPrefix = "vid_"
	jobKind  = "video.generate"
	// lifetime is how long callers can ask for a job. The database keeps records a
	// day longer.
	lifetime = 7 * 24 * time.Hour
)

// origin says where a job runs.
type origin struct {
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Connection    string `json:"provider_revision"`
	ProviderJobID string `json:"provider_job_id"`
}

func newOrigin(model provider.Model, job *modality.VideoJob) origin {
	return origin{Provider: model.Provider, Model: model.ID, Connection: model.ConnectionDeploymentID, ProviderJobID: job.JobID}
}

// claims is what the identifier of a job carries that has no record.
type claims struct {
	Origin origin `json:"origin"`
	KeyID  string `json:"key_id"` // of the caller who submitted the job
}

// job is a job of the caller.
type job struct {
	id     string // as the caller knows it
	origin origin
	record *jobs.Job // nil in the evaluation modes
}

func notFound() error {
	return apierror.NewError(http.StatusNotFound, "invalid_request_error", "job_not_found", "id", "Video job was not found.")
}

// find returns the job that a request is about. A project does not learn whether a
// job of another project exists.
func (h *Handler) find(c *gin.Context) (*job, error) {
	snapshot, err := endpoint.Snapshot(c, h.deps.Runtime)
	if err != nil {
		return nil, err
	}
	id, auth := c.Param("id"), middleware.GetAuthContext(c)
	if snapshot.Config.Auth.Mode != config.AuthModeProject {
		signed, _, err := capability.Open[claims](snapshot.Config.Security.TokenSigning, idPrefix, id)
		if err != nil {
			return nil, notFound()
		}
		if signed.KeyID != auth.KeyID {
			return nil, apierror.NewError(http.StatusForbidden, "permission_error", "job_not_owned", "id", "Video job was created by a different API key.")
		}
		return &job{id: id, origin: signed.Origin}, nil
	}

	key, ok := strings.CutPrefix(id, idPrefix)
	if parsed, err := uuid.Parse(key); !ok || err != nil || parsed.String() != key {
		return nil, notFound()
	}
	if h.deps.Jobs == nil {
		return nil, unavailable("job_authority_unavailable", "Durable video jobs are unavailable.")
	}
	ctx := c.Request.Context()
	record, err := h.deps.Jobs.Get(ctx, auth.ProjectID, key)
	if errors.Is(err, jobs.ErrNotFound) {
		return nil, notFound()
	}
	if err != nil {
		return nil, endpoint.StoreError(ctx, err)
	}
	if record.Kind != jobKind || time.Since(record.CreatedAt) > lifetime {
		return nil, notFound()
	}
	found := &job{id: id, record: &record}
	if len(record.ResultPayload) > 0 {
		if err := json.Unmarshal(record.ResultPayload, &found.origin); err != nil {
			slog.ErrorContext(ctx, "video job has an invalid record", "job_id", key, "error", err)
			return nil, unavailable("job_record_invalid", "The durable video job record is invalid.")
		}
	}
	return found, nil
}

// connect returns the adapter for the connection that owns a job, and its model. The
// certification policy has to admit what the caller wants to do.
func (h *Handler) connect(c *gin.Context, job *job, operations ...protocolv1.OperationKey) (modality.VideoAdapter, provider.Model, error) {
	snapshot, err := endpoint.Snapshot(c, h.deps.Runtime)
	if err != nil {
		return nil, provider.Model{}, err
	}
	var adapter modality.VideoAdapter
	registry, model, err := snapshot.Registry.Continuation(job.origin.Provider, job.origin.Connection, job.origin.Model)
	if err == nil {
		adapter, err = h.adapter(registry, model.ID)
	}
	if err != nil {
		slog.WarnContext(c.Request.Context(), "the connection of a video job is not active", "job_id", job.id, "error", err)
		return nil, provider.Model{}, apierror.NewError(http.StatusConflict, "conflict_error", "job_authority_unavailable", "id", "The provider revision that owns this job is not active; restore it and retry.")
	}
	for _, operation := range operations {
		if err := endpoint.Admit(registry, model.ID, endpoint.Selection{Endpoint: "video", Operation: operation}); err != nil {
			return nil, provider.Model{}, err
		}
	}
	return adapter, model, nil
}

// recorded returns the status of a job of which the record says all that there is to
// know. It returns nil if the provider has to be asked.
func (j *job) recorded() *modality.VideoStatus {
	if j.record == nil {
		return nil
	}
	status := &modality.VideoStatus{JobID: j.id, CreatedAt: j.record.CreatedAt.Unix()}
	if j.record.CompletedAt != nil {
		status.CompletedAt = j.record.CompletedAt.Unix()
	}
	switch state := j.record.State; {
	case state == jobs.JobFailed:
		status.Status = modality.VideoFailed
		status.Error = &modality.VideoError{Type: "provider_error", Code: j.record.ErrorCode, Message: j.record.ErrorMessage}
	case state == jobs.JobCanceled:
		status.Status = modality.VideoCanceled
	case state == jobs.JobIndeterminate:
		status.Status = modality.VideoIndeterminate
		status.Error = &modality.VideoError{
			Type: "provider_error", Code: "provider_outcome_unknown",
			Message: "It is not known whether the provider accepted this job. If it did, the video cannot be retrieved.",
		}
	case j.origin.ProviderJobID == "":
		status.Status = modality.VideoQueued // the submission goes on
	default:
		return nil
	}
	return status
}

// follow asks the provider how a job is doing, and records how it ended.
func (h *Handler) follow(ctx context.Context, job *job, adapter modality.VideoAdapter) (*modality.VideoStatus, error) {
	status, err := adapter.GetStatus(ctx, job.origin.ProviderJobID)
	if err == nil && status == nil {
		err = apierror.InvalidResponse("Video provider returned an empty job status.")
	}
	if err != nil {
		return nil, h.deps.Failed(ctx, job.origin.Provider, err)
	}
	if outcome, ended := outcomeOf(status); ended {
		if err := h.finish(ctx, job, outcome); err != nil {
			return nil, err
		}
	}
	// The first outcome stays, whatever the provider says later.
	if known := job.recorded(); known != nil {
		return known, nil
	}
	return job.describe(status), nil
}

// succeeded reports whether the record says that the video is finished.
func (j *job) succeeded() bool { return j.record != nil && j.record.State == jobs.JobSucceeded }

// describe turns what the provider says about a job that runs or has succeeded into
// what the caller gets.
func (j *job) describe(status *modality.VideoStatus) *modality.VideoStatus {
	status.JobID = j.id
	if j.record != nil {
		status.CreatedAt = j.record.CreatedAt.Unix()
	}
	if j.succeeded() {
		status.Status = modality.VideoCompleted
		if status.CompletedAt == 0 && j.record.CompletedAt != nil {
			status.CompletedAt = j.record.CompletedAt.Unix()
		}
	}
	if status.Status == modality.VideoCompleted {
		status.Error, status.Progress = nil, 1
		if status.Result == nil {
			status.Result = &modality.VideoResult{}
		}
		status.Result.DownloadURL = "/v1/videos/" + j.id + "/content"
		status.Result.ContentType = cmp.Or(strings.TrimSpace(status.Result.ContentType), "video/mp4")
	}
	return status
}

func outcomeOf(status *modality.VideoStatus) (outcome jobs.Outcome, ended bool) {
	switch status.Status {
	case modality.VideoCompleted:
		return jobs.Outcome{State: jobs.JobSucceeded}, true
	case modality.VideoCanceled:
		return jobs.Outcome{State: jobs.JobCanceled}, true
	case modality.VideoFailed:
		var reason modality.VideoError
		if status.Error != nil {
			reason = *status.Error
		}
		return jobs.Outcome{
			State:        jobs.JobFailed,
			ErrorCode:    cmp.Or(strings.TrimSpace(reason.Code), "video_job_failed"),
			ErrorMessage: cmp.Or(strings.TrimSpace(reason.Message), "The provider did not finish the video and gave no reason."),
		}, true
	}
	return jobs.Outcome{}, false
}

// finish records how a job ended. If the record names an outcome already, that one
// stays, and the job says so.
func (h *Handler) finish(ctx context.Context, job *job, outcome jobs.Outcome) error {
	if job.record == nil || job.record.State.Terminal() {
		return nil
	}
	return h.update(ctx, job, func(ctx context.Context) (jobs.Job, error) {
		return h.deps.Jobs.Finish(ctx, job.record.TenantID, job.record.ID, outcome)
	})
}

// wantCanceled records that the caller does not want a job any more.
func (h *Handler) wantCanceled(ctx context.Context, job *job) error {
	if job.record == nil {
		return nil
	}
	return h.update(ctx, job, func(ctx context.Context) (jobs.Job, error) {
		return h.deps.Jobs.RequestCancellation(ctx, job.record.TenantID, job.record.ID)
	})
}

// update changes a record, even if the caller has gone in the meantime.
func (h *Handler) update(ctx context.Context, job *job, change func(context.Context) (jobs.Job, error)) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer cancel()
	record, err := change(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "video job could not be updated", "job_id", job.id, "error", err)
		return unavailable("job_persistence_failed", "The state of the video job could not be persisted.")
	}
	job.record = &record
	return nil
}

// canceled reports whether a job has been canceled. It returns an error if it cannot
// be canceled any more.
func canceled(job *job) (bool, error) {
	if job.record == nil {
		return false, nil
	}
	immutable := func(message string) error {
		return apierror.NewError(http.StatusConflict, "conflict_error", "job_immutable", "id", message)
	}
	switch job.record.State {
	case jobs.JobCanceled:
		return true, nil
	case jobs.JobSucceeded, jobs.JobFailed:
		return false, immutable("The video job has ended already.")
	case jobs.JobIndeterminate:
		return false, immutable("It is not known whether the provider accepted this job, so it cannot be canceled.")
	}
	if job.origin.ProviderJobID == "" {
		return false, apierror.NewError(http.StatusConflict, "conflict_error", "job_not_cancelable", "id", "The video job is still being submitted.")
	}
	return false, nil
}
