package sqlite

import (
	"context"
	"database/sql"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/internal/sqlstore"
)

const cleanupTaskColumns = `id, '', project_id, polaris_id, kind,
	COALESCE(blob_key, ''), COALESCE(blob_namespace, ''), COALESCE(provider, ''), COALESCE(provider_namespace, ''),
	COALESCE(provider_cleanup_scope, ''), COALESCE(provider_file_id, ''), COALESCE(model_id, ''), COALESCE(operation, ''),
	COALESCE(purpose, ''), provider_expires_at, attempt_count, available_at, lease_token, lease_expires_at,
	COALESCE(last_error, ''), created_at`

// TombstoneFile deletes a file for clients and schedules the deletion of
// everything outside the database.
func (s *Store) TombstoneFile(ctx context.Context, polarisID string, deletedAt time.Time) error {
	return sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		state, err := fileState(ctx, tx, polarisID)
		if err != nil || state == store.FileLifecycleDeleting {
			return err
		}
		return tombstone(ctx, tx, []string{polarisID}, deletedAt)
	})
}

// TombstoneExpiredFiles tombstones up to limit active files that have expired.
func (s *Store) TombstoneExpiredFiles(ctx context.Context, now time.Time, limit int) (int64, error) {
	return s.tombstoneSelected(ctx, now, limit, `
		SELECT polaris_id FROM files
		WHERE lifecycle_state = 'active' AND expires_at <= $1
		ORDER BY expires_at, polaris_id
		LIMIT $2
	`)
}

// TombstoneAbandonedFileUploads tombstones up to limit staged files. A staged
// file whose cleanup is not scheduled for later is abandoned, also when it has
// no cleanup task at all.
func (s *Store) TombstoneAbandonedFileUploads(ctx context.Context, now time.Time, limit int) (int64, error) {
	return s.tombstoneSelected(ctx, now, limit, `
		SELECT polaris_id FROM files AS file
		WHERE lifecycle_state = 'staging' AND NOT EXISTS (
			SELECT 1 FROM file_cleanup_tasks AS task
			WHERE task.polaris_id = file.polaris_id AND task.completed_at IS NULL AND task.available_at > $1
		)
		ORDER BY created_at, polaris_id
		LIMIT $2
	`)
}

func (s *Store) tombstoneSelected(ctx context.Context, now time.Time, limit int, selection string) (int64, error) {
	if err := sqlstore.CheckLimit(limit); err != nil {
		return 0, err
	}
	var polarisIDs []string
	err := sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) (err error) {
		polarisIDs, err = sqlstore.List(ctx, tx, "select files to delete", sqlstore.Scalar[string], selection, sqlstore.Time(now), limit)
		if err != nil || len(polarisIDs) == 0 {
			return err
		}
		return tombstone(ctx, tx, polarisIDs, now)
	})
	if err != nil {
		return 0, err
	}
	return int64(len(polarisIDs)), nil
}

// tombstone ends the use of files that are not tombstoned yet, and schedules the
// deletion of their objects and provider files.
func tombstone(ctx context.Context, tx *sql.Tx, polarisIDs []string, at time.Time) error {
	at = sqlstore.TimeOrNow(at)
	if err := scheduleBlobCleanup(ctx, tx, polarisIDs, at); err != nil {
		return err
	}
	if _, err := sqlstore.Exec(ctx, tx, "retire provider handles", `
		UPDATE file_provider_handles SET retired_at = $2 WHERE polaris_id IN (SELECT value FROM json_each($1)) AND retired_at IS NULL
	`, sqlstore.JSON(polarisIDs), at); err != nil {
		return err
	}
	if err := scheduleRetiredHandles(ctx, tx, polarisIDs, at); err != nil {
		return err
	}
	if _, err := sqlstore.Exec(ctx, tx, "tombstone files", `
		UPDATE files SET lifecycle_state = 'deleting', deleted_at = $2 WHERE polaris_id IN (SELECT value FROM json_each($1))
	`, sqlstore.JSON(polarisIDs), at); err != nil {
		return err
	}
	_, err := purgeFiles(ctx, tx, polarisIDs)
	return err
}

// scheduleBlobCleanup sets the time at which the objects of the files are
// deleted.
func scheduleBlobCleanup(ctx context.Context, tx *sql.Tx, polarisIDs []string, at time.Time) error {
	_, err := sqlstore.Exec(ctx, tx, "schedule object cleanup", `
		INSERT INTO file_cleanup_tasks (id, project_id, polaris_id, kind, blob_key, blob_namespace, available_at)
		SELECT lower(hex(randomblob(16))), project_id, polaris_id, 'blob', blob_key, blob_namespace, $2
		FROM files WHERE polaris_id IN (SELECT value FROM json_each($1)) AND blob_key IS NOT NULL
		ON CONFLICT (polaris_id, blob_key) WHERE kind = 'blob'
		DO UPDATE SET available_at = EXCLUDED.available_at, completed_at = NULL
	`, sqlstore.JSON(polarisIDs), sqlstore.Time(at))
	return err
}

const insertProviderCleanup = `
	INSERT INTO file_cleanup_tasks (id, project_id, polaris_id, kind, provider, provider_namespace,
		provider_cleanup_scope, provider_file_id, model_id, operation, purpose, provider_expires_at, available_at)
	SELECT lower(hex(randomblob(16))), file.project_id, file.polaris_id, 'provider', `

// scheduleRetiredHandles makes sure that every retired handle of the files has a
// cleanup task.
func scheduleRetiredHandles(ctx context.Context, tx *sql.Tx, polarisIDs []string, at time.Time) error {
	_, err := sqlstore.Exec(ctx, tx, "schedule provider file cleanup", insertProviderCleanup+`
			handle.provider, handle.provider_namespace, handle.provider_cleanup_scope, handle.provider_file_id,
			handle.model_id, handle.operation, handle.purpose, handle.expires_at, $2
		FROM file_provider_handles AS handle JOIN files AS file USING (polaris_id)
		WHERE handle.polaris_id IN (SELECT value FROM json_each($1)) AND handle.retired_at IS NOT NULL
		ON CONFLICT DO NOTHING
	`, sqlstore.JSON(polarisIDs), sqlstore.TimeOrNow(at))
	return err
}

// scheduleProviderCleanup schedules the deletion of a provider file that never
// became a handle.
func scheduleProviderCleanup(ctx context.Context, tx *sql.Tx, handle store.FileProviderHandle, at time.Time) error {
	_, err := sqlstore.Exec(ctx, tx, "schedule provider file cleanup", insertProviderCleanup+`
			$2, $3, $4, $5, $6, $7, $8, $9, $10
		FROM files AS file WHERE file.polaris_id = $1
		ON CONFLICT DO NOTHING
	`, handle.PolarisID, handle.Provider, handle.Namespace, handle.CleanupScope, handle.ProviderFileID,
		handle.ModelID, handle.Operation, string(handle.Purpose), sqlstore.NullTime(handle.ExpiresAt), sqlstore.TimeOrNow(at))
	return err
}

// purgeFiles deletes the tombstoned files of which nothing is left outside the
// database.
func purgeFiles(ctx context.Context, tx *sql.Tx, polarisIDs []string) (int64, error) {
	return sqlstore.Exec(ctx, tx, "purge files", `
		DELETE FROM files AS file
		WHERE file.polaris_id IN (SELECT value FROM json_each($1)) AND file.lifecycle_state = 'deleting'
		  AND NOT EXISTS (
			SELECT 1 FROM file_cleanup_tasks AS task WHERE task.polaris_id = file.polaris_id AND task.completed_at IS NULL
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM file_provider_materialization_claims AS claim WHERE claim.polaris_id = file.polaris_id
		  )
	`, sqlstore.JSON(polarisIDs))
}

// ClaimFileCleanupTask leases the oldest due task. The tasks of staged files
// have to wait until the upload is tombstoned.
func (s *Store) ClaimFileCleanupTask(ctx context.Context, now time.Time, lease time.Duration) (*store.FileCleanupTask, error) {
	leaseExpiresAt := sqlstore.Time(now.Add(lease))
	var task *store.FileCleanupTask
	err := sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) (err error) {
		task, err = sqlstore.Find(ctx, tx, "find cleanup task", sqlstore.ScanCleanupTask,
			`SELECT `+cleanupTaskColumns+` FROM file_cleanup_tasks WHERE id = (
				SELECT task.id FROM file_cleanup_tasks AS task JOIN files AS file USING (polaris_id)
				WHERE task.completed_at IS NULL AND task.available_at <= $1
				  AND (task.lease_expires_at IS NULL OR task.lease_expires_at <= $1)
				  AND file.lifecycle_state <> 'staging'
				ORDER BY task.available_at, task.created_at, task.id
				LIMIT 1
			)`, sqlstore.Time(now))
		if err != nil || task == nil {
			return err
		}
		task.LeaseToken++
		task.AttemptCount++
		task.LeaseExpiresAt = &leaseExpiresAt
		_, err = sqlstore.Exec(ctx, tx, "lease cleanup task", `
			UPDATE file_cleanup_tasks SET lease_token = $2, attempt_count = $3, lease_expires_at = $4 WHERE id = $1
		`, task.ID, task.LeaseToken, task.AttemptCount, leaseExpiresAt)
		return err
	})
	if err != nil {
		return nil, err
	}
	return task, nil
}

// CompleteFileCleanupTask ends a task and reports whether it was the last trace
// of the file.
func (s *Store) CompleteFileCleanupTask(ctx context.Context, taskID string, leaseToken int64, completedAt time.Time) (bool, error) {
	var purged int64
	err := sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		polarisID, err := sqlstore.Find(ctx, tx, "look up cleanup task", sqlstore.Scalar[string],
			`SELECT polaris_id FROM file_cleanup_tasks WHERE id = $1`, taskID)
		if err != nil {
			return err
		}
		if polarisID == nil {
			return store.ErrFileCleanupLeaseLost
		}
		if err := endCleanupLease(ctx, tx, `
			UPDATE file_cleanup_tasks SET completed_at = $3, lease_expires_at = NULL, last_error = NULL
			WHERE id = $1 AND lease_token = $2 AND completed_at IS NULL
		`, taskID, leaseToken, sqlstore.TimeOrNow(completedAt)); err != nil {
			return err
		}
		if _, err := sqlstore.Exec(ctx, tx, "delete provider handle", `
			DELETE FROM file_provider_handles WHERE (polaris_id, provider_namespace, provider_file_id) = (
				SELECT polaris_id, provider_namespace, provider_file_id FROM file_cleanup_tasks WHERE id = $1
			)
		`, taskID); err != nil {
			return err
		}
		purged, err = purgeFiles(ctx, tx, []string{*polarisID})
		return err
	})
	return err == nil && purged > 0, err
}

// RetryFileCleanupTask gives a failed task back until availableAt.
func (s *Store) RetryFileCleanupTask(ctx context.Context, taskID string, leaseToken int64, availableAt time.Time, reason string) error {
	return endCleanupLease(ctx, s.db, `
		UPDATE file_cleanup_tasks SET available_at = $3, lease_expires_at = NULL, last_error = $4
		WHERE id = $1 AND lease_token = $2 AND completed_at IS NULL
	`, taskID, leaseToken, sqlstore.Time(availableAt), sqlstore.LastError(reason))
}

func endCleanupLease(ctx context.Context, db sqlstore.DB, statement string, args ...any) error {
	ended, err := sqlstore.Exec(ctx, db, "end cleanup lease", statement, args...)
	if err == nil && ended == 0 {
		return store.ErrFileCleanupLeaseLost
	}
	return err
}

// ListFileCleanupScopes returns every object store and provider account in which
// the server may still have to delete something.
func (s *Store) ListFileCleanupScopes(ctx context.Context, now time.Time) ([]store.FileCleanupScope, error) {
	return sqlstore.List(ctx, s.db, "list cleanup scopes", sqlstore.ScanCleanupScope, `
		SELECT kind, provider, scope FROM (
			SELECT 'blob' AS kind, '' AS provider, blob_namespace AS scope
			FROM files WHERE blob_key IS NOT NULL AND lifecycle_state <> 'deleting'
			UNION
			SELECT 'provider', provider, provider_cleanup_scope
			FROM file_provider_handles WHERE retired_at IS NULL AND (expires_at IS NULL OR expires_at > $1)
			UNION
			SELECT 'provider', provider, provider_cleanup_scope
			FROM file_provider_materialization_claims WHERE lease_expires_at > $1
			UNION
			SELECT kind, COALESCE(provider, ''), COALESCE(blob_namespace, provider_cleanup_scope)
			FROM file_cleanup_tasks
			WHERE completed_at IS NULL AND (provider_expires_at IS NULL OR provider_expires_at > $1)
		) AS scopes
		WHERE scope <> ''
		ORDER BY kind, provider, scope
	`, sqlstore.Time(now))
}
