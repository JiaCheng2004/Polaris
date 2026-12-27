// Package idempotency makes sure that a request with an idempotency key takes
// effect at most once. A key is claimed before the work starts and keeps the
// response afterwards.
package idempotency

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/JiaCheng2004/Polaris/internal/durable/backlog"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) (*Repository, error) {
	if pool == nil {
		return nil, errors.New("idempotency pool is required")
	}
	return &Repository{pool: pool}, nil
}

// Claim takes ownership of a key, or reports what happened to it before. The
// same key with different input is an ErrInputConflict.
func (repository *Repository) Claim(ctx context.Context, command ClaimCommand) (Claim, error) {
	if err := command.validate(); err != nil {
		return Claim{}, err
	}
	claim := Claim{
		Outcome: OutcomeAcquired,
		Record: Record{
			ID: command.RecordID, ProjectID: command.ProjectID, Operation: command.Operation, ClaimToken: rand.Text(),
		},
		KeyHash:   sha256.Sum256([]byte(command.Key)),
		InputHash: command.InputHash,
	}
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Claim{}, fmt.Errorf("begin idempotency claim: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	stored, err := insertOrLock(ctx, tx, command, claim)
	if err != nil {
		return Claim{}, err
	}
	switch {
	case stored.inserted:
		return claim, commitClaim(ctx, tx)
	case stored.expired:
		// The retention is over, so the key is free again.
	case !stored.sameInput:
		return Claim{}, ErrInputConflict
	case stored.state == "completed":
		return stored.observed(claim, OutcomeReplay), nil
	case stored.state == "indeterminate":
		return stored.observed(claim, OutcomeIndeterminate), nil
	case !stored.leaseExpired:
		return stored.observed(claim, OutcomeInProgress), nil
	case stored.dispatched:
		if _, err := tx.Exec(ctx, `
			UPDATE idempotency_records
			SET state = 'indeterminate', claim_token = NULL, lease_expires_at = NULL,
			    error_code = 'owner_lost_after_dispatch', updated_at = clock_timestamp(),
			    completed_at = clock_timestamp(), version = version + 1
			WHERE id = $1::uuid
		`, stored.id); err != nil {
			return Claim{}, fmt.Errorf("mark abandoned idempotency claim indeterminate: %w", err)
		}
		return stored.observed(claim, OutcomeIndeterminate), commitClaim(ctx, tx)
	}

	// The previous record is outdated, or its owner vanished before any provider
	// work. A new token fences that owner off.
	if _, err := tx.Exec(ctx, `DELETE FROM idempotency_records WHERE id = $1::uuid`, stored.id); err != nil {
		return Claim{}, fmt.Errorf("delete outdated idempotency record: %w", err)
	}
	if _, err := insertOrLock(ctx, tx, command, claim); err != nil {
		return Claim{}, err
	}
	return claim, commitClaim(ctx, tx)
}

func commitClaim(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit idempotency claim: %w", err)
	}
	return nil
}

type storedRecord struct {
	inserted     bool
	id           string
	sameInput    bool
	state        string
	dispatched   bool
	expired      bool
	leaseExpired bool
	result       *Result
}

// observed describes the stored record to a caller that does not own it.
func (stored storedRecord) observed(claim Claim, outcome Outcome) Claim {
	claim.Outcome = outcome
	claim.Record.ID = stored.id
	claim.Record.ClaimToken = ""
	if outcome == OutcomeReplay {
		claim.Record.Result = stored.result
	}
	return claim
}

// insertOrLock stores the claim, or locks the record that already has the key.
// Doing both in one statement leaves no gap in which the record could be
// released.
func insertOrLock(ctx context.Context, tx pgx.Tx, command ClaimCommand, claim Claim) (storedRecord, error) {
	var stored storedRecord
	var status *int
	var result Result
	err := tx.QueryRow(ctx, `
		INSERT INTO idempotency_records AS stored (
			id, project_id, operation, key_hash, input_hash, state, claim_token, lease_expires_at, expires_at
		) VALUES (
			$1::uuid, $2::uuid, $3, $4, $5, 'claimed', $6,
			clock_timestamp() + $7::bigint * interval '1 microsecond',
			clock_timestamp() + $8::bigint * interval '1 microsecond'
		)
		ON CONFLICT (project_id, operation, key_hash) DO UPDATE SET updated_at = stored.updated_at
		RETURNING COALESCE(claim_token = $6, false), id::text, input_hash = $5, state, dispatched_at IS NOT NULL,
		          expires_at <= clock_timestamp(), COALESCE(lease_expires_at <= clock_timestamp(), false),
		          response_status, response_headers, response_body, COALESCE(response_body_encoding, ''),
		          COALESCE(response_body_key_id, ''), response_body_nonce
	`, claim.Record.ID, claim.Record.ProjectID, claim.Record.Operation, claim.KeyHash[:], claim.InputHash[:],
		claim.Record.ClaimToken, command.LeaseDuration.Microseconds(), command.Retention.Microseconds(),
	).Scan(
		&stored.inserted, &stored.id, &stored.sameInput, &stored.state, &stored.dispatched,
		&stored.expired, &stored.leaseExpired,
		&status, &result.Headers, &result.Body, &result.BodyEncoding, &result.BodyKeyID, &result.BodyNonce,
	)
	if err != nil {
		return storedRecord{}, fmt.Errorf("claim idempotency key: %w", err)
	}
	if status != nil {
		result.Status = *status
		stored.result = &result
	}
	return stored, nil
}

// MarkDispatched records that provider work may have started. From then on the
// key is never handed to another request.
func (repository *Repository) MarkDispatched(ctx context.Context, claim Claim) error {
	return transition(ctx, repository.pool, claim, `dispatched_at = COALESCE(dispatched_at, clock_timestamp())`)
}

func (repository *Repository) Complete(ctx context.Context, claim Claim, result Result) error {
	return complete(ctx, repository.pool, claim, result)
}

// CompleteTx stores the response in the transaction that creates the resource,
// so that neither can exist without the other.
func CompleteTx(ctx context.Context, tx pgx.Tx, completion Completion) error {
	if tx == nil {
		return errors.New("idempotency transaction is required")
	}
	return complete(ctx, tx, completion.Claim, completion.Result)
}

type execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func complete(ctx context.Context, database execer, claim Claim, result Result) error {
	if err := result.validate(); err != nil {
		return err
	}
	headers := result.Headers
	if len(headers) == 0 {
		headers = json.RawMessage(`{}`)
	}
	return transition(ctx, database, claim, `
		state = 'completed', claim_token = NULL, lease_expires_at = NULL, completed_at = clock_timestamp(),
		response_status = $4, response_headers = $5::jsonb, response_body = $6,
		response_body_encoding = NULLIF($7, ''), response_body_key_id = NULLIF($8, ''), response_body_nonce = $9`,
		result.Status, headers, result.Body, result.BodyEncoding, result.BodyKeyID, result.BodyNonce)
}

// MarkIndeterminate records that the outcome is unknown. The key then stays
// unusable until its retention ends.
func (repository *Repository) MarkIndeterminate(ctx context.Context, claim Claim, errorCode string) error {
	return transition(ctx, repository.pool, claim, `
		state = 'indeterminate', claim_token = NULL, lease_expires_at = NULL,
		completed_at = clock_timestamp(), error_code = $4`, errorCode)
}

// owned selects the record of a claim. The token alone proves ownership,
// because every takeover replaces it. An owner that outlived its lease can
// therefore still store its result, as long as nobody else took the key.
const owned = ` WHERE project_id = $1::uuid AND id = $2::uuid AND claim_token = $3 AND state = 'claimed'`

func transition(ctx context.Context, database execer, claim Claim, assignments string, arguments ...any) error {
	arguments = append([]any{claim.Record.ProjectID, claim.Record.ID, claim.Record.ClaimToken}, arguments...)
	result, err := database.Exec(ctx, `
		UPDATE idempotency_records
		SET updated_at = clock_timestamp(), version = version + 1, `+assignments+owned, arguments...)
	if err != nil {
		return fmt.Errorf("update idempotency claim: %w", err)
	}
	if result.RowsAffected() != 1 {
		return ErrClaimLost
	}
	return nil
}

// Release frees the key for another attempt. The owner may do so only if it knows
// that no provider work was started, even when it had marked the key as dispatched.
func (repository *Repository) Release(ctx context.Context, claim Claim) error {
	result, err := repository.pool.Exec(ctx, `DELETE FROM idempotency_records`+owned,
		claim.Record.ProjectID, claim.Record.ID, claim.Record.ClaimToken)
	if err != nil {
		return fmt.Errorf("release idempotency claim: %w", err)
	}
	if result.RowsAffected() != 1 {
		return ErrClaimLost
	}
	return nil
}

// PurgeExpired deletes records whose retention is over, batch by batch. A claim
// that is still leased stays, because its owner may be about to complete it.
func (repository *Repository) PurgeExpired(ctx context.Context, batch int) (int64, error) {
	return backlog.Drain(ctx, batch, func(ctx context.Context, limit int) (int64, error) {
		result, err := repository.pool.Exec(ctx, `
			DELETE FROM idempotency_records
			WHERE id IN (
				SELECT id FROM idempotency_records
				WHERE expires_at <= clock_timestamp()
				  AND (state <> 'claimed' OR lease_expires_at <= clock_timestamp())
				ORDER BY expires_at, id
				LIMIT $1
				FOR UPDATE SKIP LOCKED
			)
		`, limit)
		if err != nil {
			return 0, fmt.Errorf("purge expired idempotency records: %w", err)
		}
		return result.RowsAffected(), nil
	})
}
