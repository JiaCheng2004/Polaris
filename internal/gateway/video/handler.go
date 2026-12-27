// Package video starts video jobs at providers and lets callers follow them.
//
// A job outlives the request that started it, so its identifier has to lead back to
// the provider. For projects it is the random key of a record in the database, which
// also says who owns the job and how it ended. The evaluation modes keep no records:
// their identifiers carry, signed, what the gateway has to know.
//
//	request.go  what a request may ask for, and what it can cost
//	submit.go   handing a job over to a provider
//	job.go      finding a job again, and what is known about it
//	asset.go    sending the video
package video

import (
	"context"
	"fmt"
	"net/http"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/durable/jobs"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
	"github.com/gin-gonic/gin"
)

// Deps is what a Handler needs from the process.
type Deps struct {
	endpoint.Deps
	Jobs Jobs // project authentication does not work without it
}

// Jobs keeps the records of the jobs of projects.
type Jobs interface {
	BeginInline(ctx context.Context, job jobs.Job, task jobs.Task, workerID string, lease time.Duration) (jobs.Lease, jobs.Job, error)
	MarkDispatched(ctx context.Context, lease jobs.Lease) error
	Complete(ctx context.Context, command jobs.CompleteCommand) (jobs.Job, error)
	Get(ctx context.Context, projectID, jobID string) (jobs.Job, error)
	RequestCancellation(ctx context.Context, projectID, jobID string) (jobs.Job, error)
	Finish(ctx context.Context, projectID, jobID string, outcome jobs.Outcome) (jobs.Job, error)
}

// Handler serves the endpoints for video jobs.
type Handler struct {
	deps    Deps
	worker  string // names this process in the records
	adapter func(*provider.Registry, string) (modality.VideoAdapter, error)
}

// New returns a Handler.
func New(deps Deps) *Handler {
	return &Handler{deps: deps, worker: "gateway-" + uuid.New().String(), adapter: (*provider.Registry).GetVideoAdapter}
}

// Create handles POST /v1/videos.
func (h *Handler) Create(c *gin.Context) error {
	var req modality.VideoRequest
	if err := endpoint.DecodeJSON(c, &req); err != nil {
		return err
	}
	if err := validate(&req); err != nil {
		return err
	}
	needed := capabilities(&req)
	adapter, model, err := endpoint.Select(c, h.deps.Deps, endpoint.Selection{
		Endpoint:     "video",
		Model:        req.Model,
		Routing:      req.Routing,
		Modality:     modality.ModalityVideo,
		Capabilities: needed,
		Operation:    manifest.OperationVideoCreate,
		Features:     endpoint.Features(needed),
	}, h.adapter)
	if err != nil {
		return err
	}
	if err := validateFor(model, &req); err != nil {
		return err
	}
	req.Model, req.Routing = model.ID, nil
	if err := middleware.AdmitHardBudget(c, true, estimate(model, &req)); err != nil {
		return err
	}
	return h.submit(c, model, adapter, &req)
}

// Get handles GET /v1/videos/:id.
func (h *Handler) Get(c *gin.Context) error {
	job, err := h.find(c)
	if err != nil {
		return err
	}
	status := job.recorded()
	if status == nil {
		adapter, _, err := h.connect(c, job, manifest.OperationVideoGet)
		if err != nil {
			return err
		}
		status, err = h.follow(c.Request.Context(), job, adapter)
		switch {
		case err == nil:
		case job.succeeded():
			// The provider could only have added details.
			status = job.describe(&modality.VideoStatus{Status: modality.VideoCompleted})
		default:
			return err
		}
	}
	c.JSON(http.StatusOK, status)
	return nil
}

// Cancel handles DELETE /v1/videos/:id.
func (h *Handler) Cancel(c *gin.Context) error {
	job, err := h.find(c)
	if err != nil {
		return err
	}
	if ended, err := canceled(job); ended || err != nil {
		return noContent(c, err)
	}
	adapter, model, err := h.connect(c, job, manifest.OperationVideoCancel)
	if err != nil {
		return err
	}
	if !model.Cancelable {
		return apierror.NewError(http.StatusConflict, "conflict_error", "job_not_cancelable", "id", "This video job cannot be cancelled.")
	}
	// Every change of the record shows what others have learned about the job in the
	// meantime. The first outcome stays.
	ctx := c.Request.Context()
	if err := h.wantCanceled(ctx, job); err != nil {
		return err
	}
	if ended, err := canceled(job); ended || err != nil {
		return noContent(c, err)
	}
	if err := adapter.Cancel(ctx, job.origin.ProviderJobID); err != nil {
		return h.deps.Failed(ctx, model.Provider, err)
	}
	if err := h.finish(ctx, job, jobs.Outcome{State: jobs.JobCanceled}); err != nil {
		return err
	}
	_, err = canceled(job)
	return noContent(c, err)
}

func noContent(c *gin.Context, err error) error {
	if err == nil {
		c.Status(http.StatusNoContent)
	}
	return err
}

// Content handles GET /v1/videos/:id/content.
func (h *Handler) Content(c *gin.Context) error {
	job, err := h.find(c)
	if err != nil {
		return err
	}
	if status := job.recorded(); status != nil {
		return noVideo(status)
	}
	adapter, model, err := h.connect(c, job, manifest.OperationVideoContent, manifest.OperationVideoGet)
	if err != nil {
		return err
	}
	// Without a second attempt the first would be for nothing.
	ctx, release, err := execution.ReserveOutboundAttempts(c.Request.Context(), 2)
	if err != nil {
		return endpoint.CallError(c.Request.Context(), model.Provider, err)
	}
	defer release()
	status, err := h.follow(ctx, job, adapter)
	if err != nil {
		return err
	}
	if status.Status != modality.VideoCompleted {
		return noVideo(status)
	}
	if status.ExpiresAt > 0 && time.Now().Unix() >= status.ExpiresAt {
		return apierror.NewError(http.StatusGone, "invalid_request_error", "asset_expired", "id", "The provider has deleted this video.")
	}
	asset, err := adapter.Download(ctx, job.origin.ProviderJobID, status)
	if err == nil && (asset == nil || asset.Body == nil) {
		err = empty()
	}
	if err != nil {
		return h.deps.Failed(ctx, model.Provider, err)
	}
	defer func() { _ = asset.Body.Close() }()
	if err := send(c, asset); err != nil {
		return h.deps.Failed(ctx, model.Provider, err)
	}
	return nil
}

func noVideo(status *modality.VideoStatus) error {
	return apierror.NewError(http.StatusConflict, "conflict_error", "job_not_ready", "id",
		fmt.Sprintf("There is no video to download. The status of the job is '%s'.", status.Status))
}
