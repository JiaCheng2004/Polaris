package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/internal/sqlstore"
)

// BeginFileBlobUpload reserves space for an object that is about to be uploaded.
func (s *Store) BeginFileBlobUpload(ctx context.Context, file store.File, cleanupAfter time.Time) error {
	if err := sqlstore.CheckBlobUpload(file, cleanupAfter); err != nil {
		return err
	}
	file.LifecycleState = store.FileLifecycleStaging
	return sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		earlier, err := sqlstore.Find(ctx, tx, "look up upload", sqlstore.ScanFile,
			selectFileMetadata+` WHERE polaris_id = $1 FOR NO KEY UPDATE`, file.PolarisID)
		if err != nil {
			return err
		}
		if earlier == nil {
			err = admitFile(ctx, tx, file)
		} else if !sqlstore.SameUpload(*earlier, file) {
			err = errors.New("upload conflicts with an existing file")
		}
		if err != nil {
			return err
		}
		return scheduleBlobCleanup(ctx, tx, []string{file.PolarisID}, cleanupAfter)
	})
}

// CommitFileBlobUpload makes an uploaded file available.
func (s *Store) CommitFileBlobUpload(ctx context.Context, polarisID string, _ time.Time) error {
	return sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		state, err := lockFile(ctx, tx, polarisID)
		if err != nil {
			return err
		}
		if state != store.FileLifecycleStaging {
			return store.ErrFileUploadCleanupBegan
		}
		if _, err := sqlstore.Exec(ctx, tx, "activate file",
			`UPDATE files SET lifecycle_state = 'active' WHERE polaris_id = $1`, polarisID); err != nil {
			return err
		}
		_, err = sqlstore.Exec(ctx, tx, "cancel upload cleanup",
			`DELETE FROM file_cleanup_tasks WHERE polaris_id = $1 AND kind = 'blob'`, polarisID)
		return err
	})
}

// AbortFileBlobUpload gives the space of an unfinished upload back and schedules
// the deletion of its object.
func (s *Store) AbortFileBlobUpload(ctx context.Context, polarisID string, abortedAt time.Time) error {
	ctx, cancel := sqlstore.Detach(ctx)
	defer cancel()
	return sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		state, err := lockFile(ctx, tx, polarisID)
		if err != nil {
			return err
		}
		if state != store.FileLifecycleStaging {
			return store.ErrNotFound
		}
		return tombstone(ctx, tx, []string{polarisID}, abortedAt)
	})
}

// ClaimFileUpload makes uploads with the same key take effect once.
func (s *Store) ClaimFileUpload(ctx context.Context, claim store.FileUploadClaim, now time.Time) (store.FileUploadClaimResult, error) {
	if err := sqlstore.CheckUploadClaim(claim, now); err != nil {
		return store.FileUploadClaimResult{}, err
	}
	var result store.FileUploadClaimResult
	err := sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		// The first statement locks the row of the key. If there is none, it adds
		// one that has expired, so that new and expired keys are the same case.
		if _, err := sqlstore.Exec(ctx, tx, "lock upload claim", `
			INSERT INTO file_upload_claims AS claim (project_id, idempotency_key, input_hash, polaris_id, lease_expires_at, expires_at)
			VALUES ($1, $2, $3, $4, 'epoch', 'epoch'::timestamptz + interval '1 second')
			ON CONFLICT (project_id, idempotency_key) DO UPDATE SET lease_token = claim.lease_token
		`, claim.ProjectID, claim.Key, claim.InputHash, claim.PolarisID); err != nil {
			return err
		}
		stored, err := sqlstore.Get(ctx, tx, "read upload claim", sqlstore.ScanUploadClaim, `
			SELECT claim.input_hash, claim.polaris_id, claim.lease_token, claim.lease_expires_at, claim.expires_at,
			       claim.completed_at IS NOT NULL, COALESCE(file.lifecycle_state, '')
			FROM file_upload_claims AS claim LEFT JOIN files AS file ON file.polaris_id = claim.polaris_id
			WHERE claim.project_id = $1 AND claim.idempotency_key = $2
		`, claim.ProjectID, claim.Key)
		if err != nil {
			return err
		}
		if result = stored.Answer(claim, now); result.Outcome != store.FileUploadClaimAcquired {
			return nil
		}
		_, err = sqlstore.Exec(ctx, tx, "take upload claim", `
			UPDATE file_upload_claims
			SET input_hash = $3, polaris_id = $4, lease_token = $5, lease_expires_at = $6, expires_at = $7, completed_at = NULL
			WHERE project_id = $1 AND idempotency_key = $2
		`, claim.ProjectID, claim.Key, claim.InputHash, result.PolarisID, result.LeaseToken,
			sqlstore.Time(claim.LeaseExpiresAt), sqlstore.Time(claim.ExpiresAt))
		return err
	})
	if err != nil {
		return store.FileUploadClaimResult{}, err
	}
	return result, nil
}

// RenewFileUpload extends the lease of a running upload.
func (s *Store) RenewFileUpload(ctx context.Context, projectID, key, inputHash, polarisID string, leaseToken int64, leaseExpiresAt time.Time) error {
	return sqlstore.ExecOne(ctx, s.db, "renew upload claim", `
		UPDATE file_upload_claims SET lease_expires_at = $6
		WHERE project_id = $1 AND idempotency_key = $2 AND input_hash = $3 AND polaris_id = $4 AND lease_token = $5
		  AND completed_at IS NULL AND expires_at > $6
	`, projectID, key, inputHash, polarisID, leaseToken, sqlstore.Time(leaseExpiresAt))
}

// CompleteFileUpload makes later uploads with the same key return this file.
func (s *Store) CompleteFileUpload(ctx context.Context, projectID, key, inputHash, polarisID string, leaseToken int64, completedAt time.Time) error {
	return sqlstore.ExecOne(ctx, s.db, "complete upload claim", `
		UPDATE file_upload_claims AS claim SET completed_at = $6, lease_expires_at = $6
		WHERE project_id = $1 AND idempotency_key = $2 AND input_hash = $3 AND polaris_id = $4 AND lease_token = $5
		  AND EXISTS (
			SELECT 1 FROM files AS file
			WHERE file.polaris_id = claim.polaris_id AND file.project_id = claim.project_id AND file.lifecycle_state = 'active'
		  )
	`, projectID, key, inputHash, polarisID, leaseToken, sqlstore.TimeOrNow(completedAt))
}

// ReleaseFileUpload frees the key of a failed upload.
func (s *Store) ReleaseFileUpload(ctx context.Context, projectID, key, inputHash, polarisID string, leaseToken int64) error {
	_, err := sqlstore.Exec(ctx, s.db, "release upload claim", `
		DELETE FROM file_upload_claims AS claim
		WHERE project_id = $1 AND idempotency_key = $2 AND input_hash = $3 AND polaris_id = $4 AND lease_token = $5
		  AND NOT EXISTS (
			SELECT 1 FROM files AS file WHERE file.polaris_id = claim.polaris_id AND file.lifecycle_state = 'active'
		  )
	`, projectID, key, inputHash, polarisID, leaseToken)
	return err
}

// PurgeFileUploadClaims deletes up to limit expired claims.
func (s *Store) PurgeFileUploadClaims(ctx context.Context, now time.Time, limit int) (int64, error) {
	return s.purge(ctx, "purge upload claims", `
		DELETE FROM file_upload_claims WHERE (project_id, idempotency_key) IN (
			SELECT project_id, idempotency_key FROM file_upload_claims
			WHERE expires_at <= $1 ORDER BY expires_at LIMIT $2 FOR UPDATE SKIP LOCKED
		)
	`, now, limit)
}
