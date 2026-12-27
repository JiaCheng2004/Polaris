package jobs

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ownedTask selects a leased task by its lease token. The token alone proves
// ownership, because recovery and every new lease replace it. A worker that
// outlived its lease can therefore still store its result, as long as nobody
// else took the task.
const ownedTask = `WHERE id = $1::uuid AND tenant_id = $2::uuid AND lease_token = $3 AND state = 'leased'`

func (repository *Repository) Lease(ctx context.Context, options LeaseOptions) ([]Lease, error) {
	if err := options.validate(); err != nil {
		return nil, fmt.Errorf("validate durable task lease: %w", err)
	}
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin durable task lease: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	rows, err := tx.Query(ctx, `
		SELECT task.id::text, task.tenant_id::text, task.job_id::text
		FROM job_tasks AS task
		JOIN jobs AS job
		  ON job.tenant_id = task.tenant_id AND job.id = task.job_id
		WHERE task.state = $1
		  AND task.available_at <= clock_timestamp()
		  AND task.attempts < task.max_attempts
		  AND task.task_kind = ANY($2::text[])
		  AND job.state IN ($3, $4)
		  AND (job.cancel_requested_at IS NULL OR task.run_after_cancel)
		ORDER BY task.priority DESC, task.available_at, task.id
		FOR UPDATE OF task SKIP LOCKED
		LIMIT $5
	`, TaskReady, options.Kinds, JobQueued, JobRunning, options.Limit)
	if err != nil {
		return nil, fmt.Errorf("select durable tasks for lease: %w", err)
	}
	type candidate struct{ ID, TenantID, JobID string }
	candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[candidate])
	if err != nil {
		return nil, fmt.Errorf("read durable task candidates: %w", err)
	}

	leases := make([]Lease, 0, len(candidates))
	for _, item := range candidates {
		job, err := lockJob(ctx, tx, item.TenantID, item.JobID)
		if err != nil {
			return nil, err
		}
		if job.State != JobQueued && job.State != JobRunning {
			continue
		}

		row := tx.QueryRow(ctx, `
			UPDATE job_tasks
			SET state = $1,
				attempts = attempts + 1,
				lease_owner = $2,
				lease_token = $3,
				lease_expires_at = clock_timestamp() + ($4::bigint * interval '1 microsecond'),
				dispatched_at = NULL,
				updated_at = clock_timestamp()
			WHERE id = $5::uuid AND tenant_id = $6::uuid AND state = $7
			RETURNING `+taskColumns,
			TaskLeased, options.WorkerID, rand.Text(), options.LeaseDuration.Microseconds(), item.ID, item.TenantID, TaskReady)
		task, err := scanTask(row)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			return nil, fmt.Errorf("lease durable task: %w", err)
		}

		if job.State == JobQueued {
			if _, err := transitionJob(ctx, tx, job.TenantID, job.ID, JobQueued, JobRunning, job.Version, nil, "", ""); err != nil {
				return nil, err
			}
		}
		leases = append(leases, Lease{Task: task})
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit durable task leases: %w", err)
	}
	return leases, nil
}

func (repository *Repository) Heartbeat(ctx context.Context, lease Lease, extension time.Duration) error {
	if extension < time.Second {
		return errors.New("durable task lease extension must be at least one second")
	}
	result, err := repository.pool.Exec(ctx, `
		UPDATE job_tasks
		SET lease_expires_at = clock_timestamp() + ($4::bigint * interval '1 microsecond'),
			updated_at = clock_timestamp()
		`+ownedTask, lease.ID, lease.TenantID, lease.LeaseToken, extension.Microseconds())
	if err != nil {
		return fmt.Errorf("heartbeat durable task: %w", err)
	}
	if result.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return nil
}

func (repository *Repository) MarkDispatched(ctx context.Context, lease Lease) error {
	result, err := repository.pool.Exec(ctx, `
		UPDATE job_tasks
		SET dispatched_at = COALESCE(dispatched_at, clock_timestamp()),
			updated_at = clock_timestamp()
		`+ownedTask, lease.ID, lease.TenantID, lease.LeaseToken)
	if err != nil {
		return fmt.Errorf("mark durable task dispatched: %w", err)
	}
	if result.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return nil
}

func (repository *Repository) Complete(ctx context.Context, command CompleteCommand) (Job, error) {
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Job{}, fmt.Errorf("begin durable task completion: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	job, err := repository.CompleteTx(ctx, tx, command)
	if err != nil {
		return Job{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Job{}, fmt.Errorf("commit durable task completion: %w", err)
	}
	return job, nil
}

func (repository *Repository) CompleteTx(ctx context.Context, tx pgx.Tx, command CompleteCommand) (Job, error) {
	if tx == nil {
		return Job{}, errors.New("durable task completion transaction is required")
	}
	if err := command.validate(); err != nil {
		return Job{}, fmt.Errorf("validate durable task completion: %w", err)
	}

	var jobID string
	if err := tx.QueryRow(ctx, `
		UPDATE job_tasks
		SET state = 'done', lease_owner = NULL, lease_token = NULL, lease_expires_at = NULL,
		    updated_at = clock_timestamp(), completed_at = clock_timestamp()
		`+ownedTask+`
		RETURNING job_id::text
	`, command.Lease.ID, command.Lease.TenantID, command.Lease.LeaseToken).Scan(&jobID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Job{}, ErrLeaseLost
		}
		return Job{}, fmt.Errorf("complete durable task: %w", err)
	}

	job, err := lockJob(ctx, tx, command.Lease.TenantID, jobID)
	if err != nil {
		return Job{}, err
	}
	if command.JobTarget == "" {
		if len(command.ResultPayload) == 0 {
			return job, nil
		}
		updated, err := scanJob(tx.QueryRow(ctx, `
			UPDATE jobs
			SET result_payload = $1::jsonb, version = version + 1
			WHERE tenant_id = $2::uuid AND id = $3::uuid AND state = $4 AND version = $5
			RETURNING `+jobColumns,
			command.ResultPayload, job.TenantID, job.ID, job.State, job.Version))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return Job{}, ErrConflict
			}
			return Job{}, fmt.Errorf("record durable task result: %w", err)
		}
		return updated, nil
	}
	return transitionJob(
		ctx,
		tx,
		job.TenantID,
		job.ID,
		job.State,
		command.JobTarget,
		job.Version,
		command.ResultPayload,
		command.ErrorCode,
		command.ErrorMessage,
	)
}

func (repository *Repository) Retry(
	ctx context.Context,
	lease Lease,
	availableAt time.Time,
	lastError string,
) (TaskState, error) {
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return "", fmt.Errorf("begin durable task retry: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var attempts, maxAttempts int
	var jobID string
	if err := tx.QueryRow(ctx, `
		SELECT attempts, max_attempts, job_id::text
		FROM job_tasks
		`+ownedTask+`
		FOR UPDATE
	`, lease.ID, lease.TenantID, lease.LeaseToken).Scan(&attempts, &maxAttempts, &jobID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrLeaseLost
		}
		return "", fmt.Errorf("lock durable task for retry: %w", err)
	}

	job, err := lockJob(ctx, tx, lease.TenantID, jobID)
	if err != nil {
		return "", err
	}
	targetTaskState := TaskReady
	targetJobState := JobState("")
	targetErrorCode := ""
	switch {
	case job.State.Terminal():
		targetTaskState = TaskDead
	case job.CancelRequestedAt != nil:
		targetTaskState = TaskDead
		targetJobState = JobCanceled
		targetErrorCode = "canceled"
	case attempts >= maxAttempts:
		targetTaskState = TaskDead
		targetJobState = JobFailed
		targetErrorCode = "task_attempts_exhausted"
	}

	var nextAvailable any
	if !availableAt.IsZero() {
		nextAvailable = availableAt.UTC()
	}
	if _, err := tx.Exec(ctx, `
		UPDATE job_tasks
		SET state = $1,
			available_at = CASE WHEN $1 = $2 THEN COALESCE($3::timestamptz, clock_timestamp()) ELSE available_at END,
			lease_owner = NULL,
			lease_token = NULL,
			lease_expires_at = NULL,
			dispatched_at = NULL,
			last_error = NULLIF($4, ''),
			updated_at = clock_timestamp(),
			completed_at = CASE WHEN $1 = $5 THEN clock_timestamp() ELSE NULL END
		WHERE id = $6::uuid AND tenant_id = $7::uuid
	`, targetTaskState, TaskReady, nextAvailable, lastError, TaskDead, lease.ID, lease.TenantID); err != nil {
		return "", fmt.Errorf("retry durable task: %w", err)
	}

	if targetJobState != "" && !job.State.Terminal() && CanTransition(job.State, targetJobState) {
		if _, err := transitionJob(
			ctx,
			tx,
			job.TenantID,
			job.ID,
			job.State,
			targetJobState,
			job.Version,
			nil,
			targetErrorCode,
			lastError,
		); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit durable task retry: %w", err)
	}
	return targetTaskState, nil
}
