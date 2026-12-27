package video

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/durable/jobs"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/capability"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
)

const (
	// submitTime is how long a provider may take to accept a job.
	submitTime = 4 * time.Minute
	// recordTime is how long the database may take to store what came of it.
	recordTime = 5 * time.Second
	// leaseTime is when the maintenance of the database concludes that the process
	// that was submitting a job is gone. It has to outlast a submission.
	leaseTime = submitTime + time.Minute
)

// submit hands a job over to its provider.
func (h *Handler) submit(c *gin.Context, model provider.Model, adapter modality.VideoAdapter, req *modality.VideoRequest) error {
	call := func() (*modality.VideoJob, error) {
		// The provider starts the job whether or not the caller waits for the answer.
		// A caller who has lost the connection can ask for it again with the same
		// idempotency key, so the answer is wanted in any case.
		ctx, cancel := outlive(c.Request.Context(), submitTime)
		defer cancel()
		return endpoint.Dispatch(ctx, c, h.deps.Deps, model,
			func(ctx context.Context) (*modality.VideoJob, error) {
				job, err := adapter.Generate(ctx, req)
				if err == nil && (job == nil || blank(job.JobID)) {
					err = apierror.InvalidResponse("Video provider did not return a job id.")
				}
				return job, err
			},
			func(_ *modality.VideoJob, outcome *middleware.RequestOutcome) {
				outcome.VideoSeconds = float64(req.Duration)
				outcome.VideoResolution = req.Resolution
				outcome.VideoWithAudio = req.WithAudio
				outcome.UsageComplete = true
			})
	}
	snapshot, err := endpoint.Snapshot(c, h.deps.Runtime)
	if err != nil {
		return err
	}
	if snapshot.Config.Auth.Mode == config.AuthModeProject {
		return h.submitRecorded(c, model, call)
	}
	return submitSigned(c, snapshot.Config.Security.TokenSigning, model, call)
}

// outlive returns a context that goes on for a while when ctx is canceled, but not
// beyond the deadline of ctx.
func outlive(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	end := time.Now().Add(limit)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(end) {
		end = deadline
	}
	return context.WithDeadline(context.WithoutCancel(ctx), end)
}

// submitSigned submits a job that only its identifier will know about.
func submitSigned(c *gin.Context, keys config.KeySetConfig, model provider.Model, call func() (*modality.VideoJob, error)) error {
	if err := capability.Ready(keys); err != nil {
		return unavailable("token_signing_unavailable", "Video job identifiers cannot be signed.")
	}
	job, err := call()
	if err != nil {
		return err
	}
	id, err := capability.Issue(keys, idPrefix, claims{newOrigin(model, job), middleware.GetAuthContext(c).KeyID}, time.Now().Add(lifetime))
	if err != nil {
		return err
	}
	return answer(c, http.StatusOK, id, model, job)
}

// submitRecorded submits a job of a project. Its record exists before the provider
// is called, so a crash leaves a trace of what may have been started.
func (h *Handler) submitRecorded(c *gin.Context, model provider.Model, call func() (*modality.VideoJob, error)) error {
	if h.deps.Jobs == nil {
		return unavailable("job_authority_unavailable", "Durable video jobs are unavailable.")
	}
	ctx := c.Request.Context()
	lease, err := h.open(ctx, middleware.GetAuthContext(c).ProjectID, model)
	if err != nil {
		return endpoint.StoreError(ctx, err)
	}
	if err := h.mark(c, lease); err != nil {
		h.end(ctx, lease, jobs.JobFailed, err)
		middleware.SetRequestOutcome(c, middleware.RequestOutcome{
			Model: model.ID, Provider: model.Provider, Modality: model.Modality,
			StatusCode: err.Status, ErrorType: err.Type, Exposure: execution.Unsent,
		})
		return err
	}
	job, err := call()
	if err != nil {
		return h.unaccepted(c, lease, model, apierror.From(err))
	}

	origin, err := json.Marshal(newOrigin(model, job))
	if err == nil {
		err = h.complete(ctx, jobs.CompleteCommand{Lease: lease, ResultPayload: origin})
	}
	if err != nil {
		// Somebody has to know that the provider works on this.
		slog.ErrorContext(ctx, "accepted video job could not be recorded",
			"job_id", lease.JobID, "model", model.ID, "provider_job_id", job.JobID, "error", err)
		failure := unavailable("job_persistence_failed", "The provider accepted the job, but its durable correlation could not be persisted.")
		outcome, _ := middleware.GetRequestOutcome(c)
		outcome.StatusCode, outcome.ErrorType = failure.Status, failure.Type
		middleware.SetRequestOutcome(c, outcome)
		return failure
	}
	return answer(c, http.StatusOK, idPrefix+lease.JobID, model, job)
}

// open creates the record of a job that this process is about to submit.
func (h *Handler) open(ctx context.Context, projectID string, model provider.Model) (jobs.Lease, error) {
	request, err := json.Marshal(map[string]string{"model": model.ID, "provider": model.Provider})
	if err != nil {
		return jobs.Lease{}, err
	}
	jobID := uuid.New().String()
	lease, _, err := h.deps.Jobs.BeginInline(ctx, jobs.Job{
		ID: jobID, TenantID: projectID, Kind: jobKind, PayloadVersion: 1, RequestPayload: request,
	}, jobs.Task{
		ID: uuid.New().String(), TenantID: projectID, JobID: jobID,
		Kind: "video.provider_dispatch", DedupeKey: "provider-dispatch",
		RecoveryPolicy: jobs.RecoveryIndeterminate, MaxAttempts: 1,
	}, h.worker, leaseTime)
	return lease, err
}

// mark records that the provider is about to be called, for all who have to know
// after a crash.
func (h *Handler) mark(c *gin.Context, lease jobs.Lease) *apierror.APIError {
	ctx := c.Request.Context()
	if err := middleware.MarkIdempotencyDispatched(c); err != nil {
		slog.ErrorContext(ctx, "idempotency key could not be marked as dispatched", "job_id", lease.JobID, "error", err)
		return unavailable("idempotency_dispatch_failed", "The request could not be durably marked before provider dispatch.")
	}
	if err := h.deps.Jobs.MarkDispatched(ctx, lease); err != nil {
		return endpoint.StoreError(ctx, err)
	}
	if err := middleware.MarkHardBudgetDispatched(c); err != nil {
		return apierror.From(err)
	}
	return nil
}

// unaccepted deals with a submission that failed. Unless it is certain that the
// provider has not started the job, the caller gets an identifier: an error would
// invite them to submit the job again, and to pay for it twice.
func (h *Handler) unaccepted(c *gin.Context, lease jobs.Lease, model provider.Model, failure *apierror.APIError) error {
	ctx := c.Request.Context()
	outcome, _ := middleware.GetRequestOutcome(c)
	if refused(failure, outcome.Exposure) {
		if outcome.Exposure == execution.Exposed {
			outcome.Exposure = execution.Refused
			middleware.SetRequestOutcome(c, outcome)
		}
		h.end(ctx, lease, jobs.JobFailed, failure)
		return failure
	}

	slog.WarnContext(ctx, "it is not known whether the provider accepted a video job",
		"job_id", lease.JobID, "model", model.ID, "error_code", failure.Code, "upstream", failure.Upstream)
	h.end(ctx, lease, jobs.JobIndeterminate, failure)
	outcome.StatusCode, outcome.ErrorType, outcome.Exposure = http.StatusAccepted, "provider_dispatch_indeterminate", execution.Exposed
	middleware.SetRequestOutcome(c, outcome)
	return answer(c, http.StatusAccepted, idPrefix+lease.JobID, model, &modality.VideoJob{Status: modality.VideoIndeterminate})
}

// refused reports whether a failure means that the provider has not started the job:
// it was not reached, or answered with an error, if only in the body of its answer.
func refused(failure *apierror.APIError, exposure execution.Exposure) bool {
	return exposure != execution.Exposed || failure.Class() != apierror.ClassTransient || failure.Status == http.StatusTooManyRequests
}

// end records that a submission failed. If that is not possible, the maintenance of
// the database comes to the same conclusion later.
func (h *Handler) end(ctx context.Context, lease jobs.Lease, state jobs.JobState, failure *apierror.APIError) {
	err := h.complete(ctx, jobs.CompleteCommand{Lease: lease, JobTarget: state, ErrorCode: failure.Code, ErrorMessage: failure.Message})
	if err != nil {
		slog.ErrorContext(ctx, "failed video job could not be recorded", "job_id", lease.JobID, "state", state, "error", err)
	}
}

func (h *Handler) complete(ctx context.Context, command jobs.CompleteCommand) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer cancel()
	_, err := h.deps.Jobs.Complete(ctx, command)
	return err
}

func answer(c *gin.Context, status int, id string, model provider.Model, job *modality.VideoJob) error {
	c.JSON(status, modality.VideoJob{
		JobID:         id,
		Status:        cmp.Or(strings.TrimSpace(job.Status), modality.VideoQueued),
		EstimatedTime: job.EstimatedTime,
		Model:         model.ID,
	})
	return nil
}

func unavailable(code, message string) *apierror.APIError {
	return apierror.NewError(http.StatusServiceUnavailable, "internal_error", code, "", message)
}
