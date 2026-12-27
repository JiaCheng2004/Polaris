package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/durable/backlog"
	"github.com/jackc/pgx/v5"
)

// ReapExpired recovers every task whose lease ran out, batch by batch. A task
// is retried when that cannot repeat a provider call. Otherwise it is dead, and
// its job is indeterminate if the provider may have accepted it.
func (repository *Repository) ReapExpired(ctx context.Context, batch int) (ReapResult, error) {
	var result ReapResult
	_, err := backlog.Each(ctx, batch, repository.listExpired, func(ctx context.Context, taskID string) error {
		return repository.reap(ctx, taskID, &result)
	})
	return result, err
}

func (repository *Repository) listExpired(ctx context.Context, skip []string, limit int) ([]string, error) {
	rows, err := repository.pool.Query(ctx, `
		SELECT id::text FROM job_tasks
		WHERE state = 'leased' AND lease_expires_at <= clock_timestamp() AND id <> ALL($1::uuid[])
		ORDER BY lease_expires_at, id
		LIMIT $2
	`, skip, limit)
	if err != nil {
		return nil, fmt.Errorf("list expired durable tasks: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read expired durable tasks: %w", err)
	}
	return ids, nil
}

func (repository *Repository) reap(ctx context.Context, taskID string, result *ReapResult) error {
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin durable task recovery: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	task, err := scanTask(tx.QueryRow(ctx, `
		SELECT `+taskColumns+` FROM job_tasks
		WHERE id = $1::uuid AND state = 'leased' AND lease_expires_at <= clock_timestamp()
		FOR UPDATE
	`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock expired durable task: %w", err)
	}
	job, err := lockJob(ctx, tx, task.TenantID, task.JobID)
	if err != nil {
		return err
	}

	repeatable := task.DispatchedAt == nil || task.RecoveryPolicy == RecoverySafeRetry
	if repeatable && task.Attempts < task.MaxAttempts && !job.State.Terminal() && job.CancelRequestedAt == nil {
		if _, err := tx.Exec(ctx, `
			UPDATE job_tasks
			SET state = 'ready', available_at = clock_timestamp(), dispatched_at = NULL,
			    lease_owner = NULL, lease_token = NULL, lease_expires_at = NULL, updated_at = clock_timestamp()
			WHERE id = $1::uuid
		`, taskID); err != nil {
			return fmt.Errorf("requeue expired durable task: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit requeued durable task: %w", err)
		}
		result.Requeued++
		return nil
	}

	if _, err := tx.Exec(ctx, `
		UPDATE job_tasks
		SET state = 'dead', last_error = COALESCE(last_error, 'task lease expired'),
		    lease_owner = NULL, lease_token = NULL, lease_expires_at = NULL,
		    updated_at = clock_timestamp(), completed_at = clock_timestamp()
		WHERE id = $1::uuid
	`, taskID); err != nil {
		return fmt.Errorf("end expired durable task: %w", err)
	}
	target, errorCode := JobFailed, "task_lease_expired"
	switch {
	case task.DispatchedAt != nil && task.RecoveryPolicy == RecoveryIndeterminate:
		target, errorCode = JobIndeterminate, "provider_outcome_unknown"
	case job.CancelRequestedAt != nil:
		target, errorCode = JobCanceled, "canceled"
	}
	resolved := CanTransition(job.State, target)
	if resolved {
		if _, err := transitionJob(ctx, tx, job.TenantID, job.ID, job.State, target, job.Version, nil, errorCode,
			"task lease expired before a terminal outcome was persisted"); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit durable task recovery: %w", err)
	}
	result.Dead++
	if resolved && target == JobIndeterminate {
		result.Indeterminate++
	}
	return nil
}

// PurgeFinished deletes jobs created before the given time, batch by batch. It
// includes jobs whose outcome nobody asked for, but no job that still has a task
// to run.
func (repository *Repository) PurgeFinished(ctx context.Context, before time.Time, batch int) (int64, error) {
	return backlog.Drain(ctx, batch, func(ctx context.Context, limit int) (int64, error) {
		result, err := repository.pool.Exec(ctx, `
			WITH finished AS (
				SELECT job.tenant_id, job.id
				FROM jobs AS job
				WHERE job.created_at < $1
				  AND (
				      job.state IN ('succeeded', 'failed', 'canceled')
				      OR NOT EXISTS (
				          SELECT 1 FROM job_tasks AS task
				          WHERE task.tenant_id = job.tenant_id AND task.job_id = job.id AND task.state IN ('ready', 'leased')
				      )
				  )
				ORDER BY job.created_at
				LIMIT $2
				FOR UPDATE SKIP LOCKED
			), task AS (
				DELETE FROM job_tasks USING finished
				WHERE job_tasks.tenant_id = finished.tenant_id AND job_tasks.job_id = finished.id
			)
			DELETE FROM jobs USING finished
			WHERE jobs.tenant_id = finished.tenant_id AND jobs.id = finished.id
		`, before.UTC(), limit)
		if err != nil {
			return 0, fmt.Errorf("purge finished durable jobs: %w", err)
		}
		return result.RowsAffected(), nil
	})
}
