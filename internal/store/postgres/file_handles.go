package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/internal/sqlstore"
)

const (
	providerHandleColumns = `polaris_id, provider, provider_namespace, provider_cleanup_scope, model_id, operation,
		provider_file_id, purpose, size_bytes, mime_type, expires_at, created_at, retired_at`
	materializationClaimColumns = `claim_id, polaris_id, provider, provider_namespace, provider_cleanup_scope, model_id,
		operation, purpose, lease_expires_at, created_at`
)

// ListFileProviderHandles returns the handles that are not retired.
func (s *Store) ListFileProviderHandles(ctx context.Context, polarisID string) ([]store.FileProviderHandle, error) {
	return sqlstore.List(ctx, s.db, "list provider handles", sqlstore.ScanProviderHandle,
		`SELECT `+providerHandleColumns+` FROM file_provider_handles WHERE polaris_id = $1 AND retired_at IS NULL`, polarisID)
}

// RetireFileProviderHandles stops the use of the provider files that an account has
// for longer than age, for up to limit files, and has them deleted after grace.
func (s *Store) RetireFileProviderHandles(ctx context.Context, provider, cleanupScope string, now time.Time, age, grace time.Duration, limit int) (int64, error) {
	if err := sqlstore.CheckLimit(limit); err != nil {
		return 0, err
	}
	uploadedBefore := sqlstore.Time(now.Add(-age))
	var polarisIDs []string
	err := sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) (err error) {
		polarisIDs, err = sqlstore.List(ctx, tx, "select files with outdated provider handles", sqlstore.Scalar[string], `
			SELECT polaris_id FROM files WHERE polaris_id IN (
				SELECT polaris_id FROM file_provider_handles
				WHERE provider = $1 AND provider_cleanup_scope = $2 AND created_at < $3 AND retired_at IS NULL
			)
			ORDER BY polaris_id
			LIMIT $4 FOR NO KEY UPDATE SKIP LOCKED
		`, provider, cleanupScope, uploadedBefore, limit)
		if err != nil || len(polarisIDs) == 0 {
			return err
		}
		if _, err := sqlstore.Exec(ctx, tx, "retire provider handles", `
			UPDATE file_provider_handles SET retired_at = $5
			WHERE polaris_id = ANY($1)
			  AND provider = $2 AND provider_cleanup_scope = $3 AND created_at < $4 AND retired_at IS NULL
		`, polarisIDs, provider, cleanupScope, uploadedBefore, sqlstore.Time(now)); err != nil {
			return err
		}
		return scheduleRetiredHandles(ctx, tx, polarisIDs, now.Add(grace))
	})
	if err != nil {
		return 0, err
	}
	return int64(len(polarisIDs)), nil
}

// ClaimFileProviderMaterialization lets one caller at a time upload a file to a
// provider.
func (s *Store) ClaimFileProviderMaterialization(ctx context.Context, claim store.FileProviderMaterializationClaim, now time.Time) error {
	if err := sqlstore.CheckMaterializationClaim(claim, now); err != nil {
		return err
	}
	return sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		state, err := lockFile(ctx, tx, claim.PolarisID)
		if err != nil {
			return err
		}
		if state != store.FileLifecycleActive {
			return store.ErrNotFound
		}
		claimed, err := sqlstore.Exec(ctx, tx, "claim provider upload", `
			INSERT INTO file_provider_materialization_claims AS claim (`+materializationClaimColumns+`)
			SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9::timestamptz, $10::timestamptz
			WHERE NOT EXISTS (
				SELECT 1 FROM file_provider_handles
				WHERE polaris_id = $2 AND provider_namespace = $4 AND retired_at IS NULL
				  AND (expires_at IS NULL OR expires_at > $12)
			)
			ON CONFLICT (polaris_id, provider_namespace) DO UPDATE SET
				claim_id = EXCLUDED.claim_id, provider = EXCLUDED.provider,
				provider_cleanup_scope = EXCLUDED.provider_cleanup_scope, model_id = EXCLUDED.model_id,
				operation = EXCLUDED.operation, purpose = EXCLUDED.purpose,
				lease_expires_at = EXCLUDED.lease_expires_at, created_at = EXCLUDED.created_at
			WHERE claim.lease_expires_at <= $11 OR claim.claim_id = EXCLUDED.claim_id
		`, claim.ClaimID, claim.PolarisID, claim.Provider, claim.Namespace, claim.CleanupScope, claim.ModelID,
			claim.Operation, string(claim.Purpose), sqlstore.Time(claim.LeaseExpiresAt), sqlstore.Time(claim.CreatedAt),
			sqlstore.Time(now), sqlstore.Time(now.Add(store.ProviderFileReserve)))
		if err == nil && claimed == 0 {
			return store.ErrFileMaterializationInProgress
		}
		return err
	})
}

// RenewFileProviderMaterialization extends the lease of a running provider
// upload.
func (s *Store) RenewFileProviderMaterialization(ctx context.Context, claimID, polarisID, namespace string, leaseExpiresAt time.Time) error {
	renewed, err := sqlstore.Exec(ctx, s.db, "renew provider upload", `
		UPDATE file_provider_materialization_claims SET lease_expires_at = $4
		WHERE claim_id = $1 AND polaris_id = $2 AND provider_namespace = $3
	`, claimID, polarisID, namespace, sqlstore.Time(leaseExpiresAt))
	if err == nil && renewed == 0 {
		return store.ErrFileMaterializationClaimLost
	}
	return err
}

// ReleaseFileProviderMaterialization ends a claim whose upload left nothing at
// the provider.
func (s *Store) ReleaseFileProviderMaterialization(ctx context.Context, claimID, polarisID, namespace string) error {
	return sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		if _, err := lockFile(ctx, tx, polarisID); err != nil {
			return err
		}
		ended, err := endMaterialization(ctx, tx, claimID, polarisID, namespace)
		if err == nil && !ended {
			return store.ErrFileMaterializationClaimLost
		}
		return err
	})
}

// endMaterialization deletes a claim, and the file if it was deleted during the
// upload and nothing else is left of it.
func endMaterialization(ctx context.Context, tx *sql.Tx, claimID, polarisID, namespace string) (bool, error) {
	ended, err := sqlstore.Exec(ctx, tx, "end provider upload", `
		DELETE FROM file_provider_materialization_claims
		WHERE claim_id = $1 AND polaris_id = $2 AND provider_namespace = $3
	`, claimID, polarisID, namespace)
	if err != nil {
		return false, err
	}
	_, err = purgeFiles(ctx, tx, []string{polarisID})
	return ended > 0, err
}

// CommitFileProviderMaterialization ends a claim with the uploaded provider file
// and returns the handle that all requests use.
func (s *Store) CommitFileProviderMaterialization(ctx context.Context, claimID string, handle store.FileProviderHandle, completedAt time.Time) (store.FileProviderMaterializationResult, error) {
	if err := sqlstore.CheckProviderHandle(handle); err != nil {
		return store.FileProviderMaterializationResult{}, err
	}
	completedAt = sqlstore.TimeOrNow(completedAt)
	if handle.CreatedAt.IsZero() {
		handle.CreatedAt = completedAt
	}
	var election sqlstore.HandleElection
	err := sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		candidate, err := readCandidate(ctx, tx, claimID, handle)
		if err != nil {
			return err
		}
		election = candidate.Elect(completedAt)
		if election.Publish {
			err = publishHandle(ctx, tx, handle)
		} else if election.Discard {
			err = scheduleProviderCleanup(ctx, tx, handle, completedAt)
		}
		if err != nil {
			return err
		}
		_, err = endMaterialization(ctx, tx, claimID, handle.PolarisID, handle.Namespace)
		return err
	})
	if err != nil {
		return store.FileProviderMaterializationResult{}, err
	}
	return election.Result, nil
}

// readCandidate locks the file and reads what decides about the uploaded
// provider file.
func readCandidate(ctx context.Context, tx *sql.Tx, claimID string, handle store.FileProviderHandle) (sqlstore.HandleCandidate, error) {
	candidate := sqlstore.HandleCandidate{Handle: handle}
	state, err := lockFile(ctx, tx, handle.PolarisID)
	if err != nil {
		return candidate, err
	}
	candidate.FileActive = state == store.FileLifecycleActive
	claim, err := sqlstore.Find(ctx, tx, "read provider upload", sqlstore.ScanMaterializationClaim,
		`SELECT `+materializationClaimColumns+` FROM file_provider_materialization_claims WHERE claim_id = $1`, claimID)
	if err != nil {
		return candidate, err
	}
	if claim != nil && !sqlstore.SameAuthority(*claim, handle) {
		return candidate, errors.New("provider file does not match the claim of its upload")
	}
	candidate.HoldsClaim = claim != nil
	if candidate.Current, err = currentHandle(ctx, tx, handle.PolarisID, handle.Namespace); err != nil {
		return candidate, err
	}
	candidate.Discarded, err = sqlstore.Scalar[bool](tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM file_cleanup_tasks
			WHERE kind = 'provider' AND polaris_id = $1 AND provider_namespace = $2 AND provider_file_id = $3
		)
	`, handle.PolarisID, handle.Namespace, handle.ProviderFileID))
	return candidate, err
}

func currentHandle(ctx context.Context, tx *sql.Tx, polarisID, namespace string) (*store.FileProviderHandle, error) {
	return sqlstore.Find(ctx, tx, "read provider handle", sqlstore.ScanProviderHandle,
		`SELECT `+providerHandleColumns+` FROM file_provider_handles WHERE polaris_id = $1 AND provider_namespace = $2`,
		polarisID, namespace)
}

// publishHandle makes the uploaded file the one that all requests use. It
// replaces a handle that is retired or expired.
func publishHandle(ctx context.Context, tx *sql.Tx, handle store.FileProviderHandle) error {
	_, err := sqlstore.Exec(ctx, tx, "publish provider handle", `
		INSERT INTO file_provider_handles (`+providerHandleColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NULL)
		ON CONFLICT (polaris_id, provider_namespace) DO UPDATE SET
			provider = EXCLUDED.provider, provider_cleanup_scope = EXCLUDED.provider_cleanup_scope,
			model_id = EXCLUDED.model_id, operation = EXCLUDED.operation, provider_file_id = EXCLUDED.provider_file_id,
			purpose = EXCLUDED.purpose, size_bytes = EXCLUDED.size_bytes, mime_type = EXCLUDED.mime_type,
			expires_at = EXCLUDED.expires_at, created_at = EXCLUDED.created_at, retired_at = NULL
	`, handle.PolarisID, handle.Provider, handle.Namespace, handle.CleanupScope, handle.ModelID, handle.Operation,
		handle.ProviderFileID, string(handle.Purpose), handle.SizeBytes, handle.MimeType,
		sqlstore.NullTime(handle.ExpiresAt), sqlstore.Time(handle.CreatedAt))
	return err
}

// AbandonFileProviderMaterialization ends a claim and schedules the deletion of
// the uploaded provider file.
func (s *Store) AbandonFileProviderMaterialization(ctx context.Context, claimID string, handle store.FileProviderHandle, abandonedAt time.Time) error {
	if err := sqlstore.CheckProviderHandle(handle); err != nil {
		return err
	}
	return sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		if _, err := lockFile(ctx, tx, handle.PolarisID); err != nil {
			return err
		}
		current, err := currentHandle(ctx, tx, handle.PolarisID, handle.Namespace)
		if err != nil {
			return err
		}
		// An earlier commit whose answer got lost may have published the file.
		published := current != nil && current.RetiredAt == nil && current.ProviderFileID == handle.ProviderFileID
		if !published {
			if err := scheduleProviderCleanup(ctx, tx, handle, abandonedAt); err != nil {
				return err
			}
		}
		_, err = endMaterialization(ctx, tx, claimID, handle.PolarisID, handle.Namespace)
		return err
	})
}

// ReapFileProviderMaterializations ends the claims of crashed provider uploads.
func (s *Store) ReapFileProviderMaterializations(ctx context.Context, now time.Time, limit int) ([]store.FileProviderMaterializationClaim, error) {
	if err := sqlstore.CheckLimit(limit); err != nil {
		return nil, err
	}
	var reaped []store.FileProviderMaterializationClaim
	err := sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		polarisIDs, err := sqlstore.List(ctx, tx, "select crashed provider uploads", sqlstore.Scalar[string], `
			SELECT polaris_id FROM files
			WHERE polaris_id IN (SELECT polaris_id FROM file_provider_materialization_claims WHERE lease_expires_at <= $1)
			LIMIT $2 FOR NO KEY UPDATE SKIP LOCKED
		`, sqlstore.Time(now), limit)
		if err != nil || len(polarisIDs) == 0 {
			return err
		}
		reaped, err = sqlstore.List(ctx, tx, "end crashed provider uploads", sqlstore.ScanMaterializationClaim, `
			DELETE FROM file_provider_materialization_claims
			WHERE polaris_id = ANY($1) AND lease_expires_at <= $2
			RETURNING `+materializationClaimColumns, polarisIDs, sqlstore.Time(now))
		if err != nil {
			return err
		}
		_, err = purgeFiles(ctx, tx, polarisIDs)
		return err
	})
	if err != nil {
		return nil, err
	}
	return reaped, nil
}
