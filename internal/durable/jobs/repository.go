// Package jobs stores asynchronous provider jobs and the leased tasks that work
// on them.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	jobColumns = `id::text, tenant_id::text, kind, payload_version, state,
		request_payload, result_payload, COALESCE(error_code, ''), COALESCE(error_message, ''),
		cancel_requested_at, version, created_at, started_at, completed_at`
	taskColumns = `id::text, tenant_id::text, job_id::text, task_kind, dedupe_key, state,
		recovery_policy, run_after_cancel, priority, payload, available_at, attempts, max_attempts,
		COALESCE(lease_owner, ''), COALESCE(lease_token, ''), lease_expires_at, dispatched_at,
		COALESCE(last_error, ''), created_at, updated_at, completed_at`
)

type Repository struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) (*Repository, error) {
	if pool == nil {
		return nil, errors.New("durable jobs pool is required")
	}
	return &Repository{pool: pool}, nil
}

func (repository *Repository) Create(ctx context.Context, job Job, initialTask Task) error {
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin durable job create: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if err := repository.CreateTx(ctx, tx, job, initialTask); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit durable job create: %w", err)
	}
	return nil
}

// BeginInline atomically creates a job and leases its initial task to the
// calling gateway instance. It is used for provider APIs that synchronously
// acknowledge an asynchronous operation: a crash before dispatch is retryable,
// while a crash after MarkDispatched is recovered as indeterminate.
func (repository *Repository) BeginInline(ctx context.Context, job Job, initialTask Task, workerID string, leaseDuration time.Duration) (Lease, Job, error) {
	if workerID == "" || leaseDuration < time.Second {
		return Lease{}, Job{}, errors.New("inline durable task requires a worker id and lease of at least one second")
	}
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Lease{}, Job{}, fmt.Errorf("begin inline durable job: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := repository.CreateTx(ctx, tx, job, initialTask); err != nil {
		return Lease{}, Job{}, err
	}
	task, err := scanTask(tx.QueryRow(ctx, `
		UPDATE job_tasks
		SET state = $1,
			attempts = attempts + 1,
			lease_owner = $2,
			lease_token = $3,
			lease_expires_at = clock_timestamp() + ($4::bigint * interval '1 microsecond'),
			updated_at = clock_timestamp()
		WHERE id = $5::uuid AND tenant_id = $6::uuid AND state = $7
		RETURNING `+taskColumns,
		TaskLeased, workerID, rand.Text(), leaseDuration.Microseconds(), initialTask.ID, initialTask.TenantID, TaskReady))
	if err != nil {
		return Lease{}, Job{}, fmt.Errorf("lease inline durable task: %w", err)
	}
	running, err := transitionJob(ctx, tx, job.TenantID, job.ID, JobQueued, JobRunning, 1, nil, "", "")
	if err != nil {
		return Lease{}, Job{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Lease{}, Job{}, fmt.Errorf("commit inline durable job: %w", err)
	}
	return Lease{Task: task}, running, nil
}

func (repository *Repository) CreateTx(ctx context.Context, tx pgx.Tx, job Job, initialTask Task) error {
	if tx == nil {
		return errors.New("durable job transaction is required")
	}
	if err := job.validateNew(); err != nil {
		return fmt.Errorf("validate durable job: %w", err)
	}
	if err := initialTask.validateNew(job); err != nil {
		return fmt.Errorf("validate initial durable task: %w", err)
	}

	requestPayload := job.RequestPayload
	if len(requestPayload) == 0 {
		requestPayload = json.RawMessage(`{}`)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO jobs (
			id, tenant_id, kind, payload_version, state, request_payload
		) VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6::jsonb)
	`, job.ID, job.TenantID, job.Kind, job.PayloadVersion, JobQueued, requestPayload); err != nil {
		return fmt.Errorf("insert durable job: %w", err)
	}
	return insertTask(ctx, tx, initialTask)
}

func insertTask(ctx context.Context, tx pgx.Tx, task Task) error {
	recoveryPolicy := task.RecoveryPolicy
	if recoveryPolicy == "" {
		recoveryPolicy = RecoveryIndeterminate
	}
	maxAttempts := task.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = 1
	}
	payload := task.Payload
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}
	var availableAt any
	if !task.AvailableAt.IsZero() {
		availableAt = task.AvailableAt.UTC()
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO job_tasks (
			id, tenant_id, job_id, task_kind, dedupe_key, state, recovery_policy,
			run_after_cancel, priority, payload, available_at, max_attempts
		) VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9, $10::jsonb,
			COALESCE($11::timestamptz, clock_timestamp()), $12
		)
	`, task.ID, task.TenantID, task.JobID, task.Kind, task.DedupeKey, TaskReady,
		recoveryPolicy, task.RunAfterCancel, task.Priority, payload, availableAt, maxAttempts); err != nil {
		return fmt.Errorf("insert durable task: %w", err)
	}
	return nil
}

func (repository *Repository) Get(ctx context.Context, tenantID, jobID string) (Job, error) {
	job, err := scanJob(repository.pool.QueryRow(ctx, `
		SELECT `+jobColumns+`
		FROM jobs
		WHERE tenant_id = $1::uuid AND id = $2::uuid
	`, tenantID, jobID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Job{}, ErrNotFound
		}
		return Job{}, fmt.Errorf("get durable job: %w", err)
	}
	return job, nil
}

// Finish records how the provider's work on a job ended and returns the job. The first
// outcome stays: a job that has ended already is returned as it is.
func (repository *Repository) Finish(ctx context.Context, tenantID, jobID string, outcome Outcome) (Job, error) {
	if !outcome.State.Terminal() {
		return Job{}, fmt.Errorf("%w: %s does not end a job", ErrInvalidTransition, outcome.State)
	}
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Job{}, fmt.Errorf("begin durable job outcome: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	job, err := lockJob(ctx, tx, tenantID, jobID)
	if err != nil || job.State.Terminal() {
		return job, err
	}
	job, err = transitionJob(ctx, tx, tenantID, jobID, job.State, outcome.State, job.Version, nil, outcome.ErrorCode, outcome.ErrorMessage)
	if err != nil {
		return Job{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Job{}, fmt.Errorf("commit durable job outcome: %w", err)
	}
	return job, nil
}

// RequestCancellation records that a job is no longer wanted. One that nobody has
// begun to work on is canceled at once.
func (repository *Repository) RequestCancellation(ctx context.Context, tenantID, jobID string) (Job, error) {
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Job{}, fmt.Errorf("begin durable job cancellation: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	job, err := lockJob(ctx, tx, tenantID, jobID)
	if err != nil {
		return Job{}, err
	}
	if job.State.Terminal() || job.CancelRequestedAt != nil {
		return job, nil
	}

	row := tx.QueryRow(ctx, `
		UPDATE jobs
		SET cancel_requested_at = clock_timestamp(),
			state = CASE WHEN state = $3 THEN $4 ELSE state END,
			completed_at = CASE WHEN state = $3 THEN clock_timestamp() ELSE completed_at END,
			version = version + 1
		WHERE tenant_id = $1::uuid AND id = $2::uuid AND version = $5
		RETURNING `+jobColumns,
		tenantID, jobID, JobQueued, JobCanceled, job.Version)
	job, err = scanJob(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Job{}, ErrConflict
		}
		return Job{}, fmt.Errorf("request durable job cancellation: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Job{}, fmt.Errorf("commit durable job cancellation: %w", err)
	}
	return job, nil
}

func transitionJob(
	ctx context.Context,
	tx pgx.Tx,
	tenantID string,
	jobID string,
	expectedState JobState,
	targetState JobState,
	expectedVersion int64,
	resultPayload json.RawMessage,
	errorCode string,
	errorMessage string,
) (Job, error) {
	if !expectedState.Valid() || !targetState.Valid() || !CanTransition(expectedState, targetState) {
		return Job{}, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, expectedState, targetState)
	}
	if len(resultPayload) > 0 && !json.Valid(resultPayload) {
		return Job{}, errors.New("durable job result payload must be valid JSON")
	}
	var payload any
	if len(resultPayload) > 0 {
		payload = resultPayload
	}
	row := tx.QueryRow(ctx, `
		UPDATE jobs
		SET state = $1,
			started_at = CASE WHEN $1 = $2 THEN COALESCE(started_at, clock_timestamp()) ELSE started_at END,
			completed_at = CASE WHEN $1 IN ($3, $4, $5, $6) THEN COALESCE(completed_at, clock_timestamp()) ELSE completed_at END,
			result_payload = CASE WHEN $7::jsonb IS NOT NULL THEN $7::jsonb ELSE result_payload END,
			error_code = NULLIF($8, ''),
			error_message = NULLIF($9, ''),
			version = version + 1
		WHERE tenant_id = $10::uuid
		  AND id = $11::uuid
		  AND state = $12
		  AND version = $13
		RETURNING `+jobColumns,
		targetState,
		JobRunning,
		JobSucceeded,
		JobFailed,
		JobCanceled,
		JobIndeterminate,
		payload,
		storable(errorCode),
		storable(errorMessage),
		tenantID,
		jobID,
		expectedState,
		expectedVersion,
	)
	job, err := scanJob(row)
	if err == nil {
		return job, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Job{}, fmt.Errorf("transition durable job: %w", err)
	}
	if _, lookupErr := lockJob(ctx, tx, tenantID, jobID); lookupErr != nil {
		return Job{}, lookupErr
	}
	return Job{}, ErrConflict
}

// storable returns a text as the database can store it. Providers write the messages,
// and one that the database refused would keep the job from ending.
func storable(text string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(text, "\uFFFD"), "\x00", "")
}

func lockJob(ctx context.Context, tx pgx.Tx, tenantID, jobID string) (Job, error) {
	job, err := scanJob(tx.QueryRow(ctx, `
		SELECT `+jobColumns+` FROM jobs WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE
	`, tenantID, jobID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("lock durable job: %w", err)
	}
	return job, nil
}

func scanJob(row pgx.Row) (Job, error) {
	var job Job
	var state string
	var requestPayload []byte
	var resultPayload []byte
	if err := row.Scan(
		&job.ID,
		&job.TenantID,
		&job.Kind,
		&job.PayloadVersion,
		&state,
		&requestPayload,
		&resultPayload,
		&job.ErrorCode,
		&job.ErrorMessage,
		&job.CancelRequestedAt,
		&job.Version,
		&job.CreatedAt,
		&job.StartedAt,
		&job.CompletedAt,
	); err != nil {
		return Job{}, err
	}
	job.State = JobState(state)
	job.RequestPayload = json.RawMessage(requestPayload)
	if len(resultPayload) > 0 && string(resultPayload) != "null" {
		job.ResultPayload = json.RawMessage(resultPayload)
	}
	return job, nil
}

func scanTask(row pgx.Row) (Task, error) {
	var task Task
	var state string
	var recoveryPolicy string
	var payload []byte
	if err := row.Scan(
		&task.ID,
		&task.TenantID,
		&task.JobID,
		&task.Kind,
		&task.DedupeKey,
		&state,
		&recoveryPolicy,
		&task.RunAfterCancel,
		&task.Priority,
		&payload,
		&task.AvailableAt,
		&task.Attempts,
		&task.MaxAttempts,
		&task.LeaseOwner,
		&task.LeaseToken,
		&task.LeaseExpiresAt,
		&task.DispatchedAt,
		&task.LastError,
		&task.CreatedAt,
		&task.UpdatedAt,
		&task.CompletedAt,
	); err != nil {
		return Task{}, err
	}
	task.State = TaskState(state)
	task.RecoveryPolicy = RecoveryPolicy(recoveryPolicy)
	task.Payload = json.RawMessage(payload)
	return task, nil
}
