// Package session makes signed realtime capabilities single-use and ends each
// session together with its hard budget reservation.
package session

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/durable/backlog"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const recordColumns = `
	jti, kind, organization_id::text, project_id::text, principal_id::text, credential_id,
	provider, model, provider_revision,
	COALESCE(budget_reservation_id::text, ''), budget_reservation_nanos,
	state, COALESCE(fencing_token::text, ''), COALESCE(terminal_action, ''), actual_nanos,
	created_at, expires_at, activated_at, terminal_at, version`

type Repository struct {
	pool    *pgxpool.Pool
	budgets *budget.Repository
}

func New(pool *pgxpool.Pool, budgets *budget.Repository) (*Repository, error) {
	if pool == nil {
		return nil, errors.New("durable session pool is required")
	}
	if budgets == nil {
		return nil, errors.New("durable session budget repository is required")
	}
	return &Repository{pool: pool, budgets: budgets}, nil
}

// Issue records only signed-capability claims. The INSERT also proves that the
// issuing credential and membership are still active and, when present, that
// the reservation belongs to the same tenant and outlives the capability.
func (repository *Repository) Issue(ctx context.Context, claims Claims) (Record, error) {
	if err := claims.validate(); err != nil {
		return Record{}, err
	}
	row := repository.pool.QueryRow(ctx, `
		INSERT INTO realtime_session_claims (
			jti, kind, organization_id, project_id, principal_id, credential_id,
			provider, model, provider_revision, budget_reservation_id,
			budget_reservation_nanos, expires_at
		)
		SELECT $1, $2, membership.organization_id, membership.project_id,
		       membership.principal_id, credential.id, $7, $8, $9,
		       NULLIF($10, '')::uuid, $11::bigint, $12::timestamptz
		FROM project_memberships AS membership
		JOIN organizations AS organization
		  ON organization.id = membership.organization_id
		 AND organization.state = 'active'
		JOIN projects AS project
		  ON project.organization_id = membership.organization_id
		 AND project.id = membership.project_id
		 AND project.state = 'active'
		JOIN principals AS principal
		  ON principal.organization_id = membership.organization_id
		 AND principal.id = membership.principal_id
		 AND principal.state = 'active'
		JOIN api_key_credentials AS credential
		  ON credential.organization_id = membership.organization_id
		 AND credential.project_id = membership.project_id
		 AND credential.principal_id = membership.principal_id
		 AND credential.id = $6
		LEFT JOIN hard_budget_reservations AS reservation
		  ON reservation.organization_id = membership.organization_id
		 AND reservation.project_id = membership.project_id
		 AND reservation.id = NULLIF($10, '')::uuid
		WHERE membership.organization_id = $3::uuid
		  AND membership.project_id = $4::uuid
		  AND membership.principal_id = $5::uuid
		  AND membership.state = 'active'
		  AND credential.revoked_at IS NULL
		  AND (credential.expires_at IS NULL OR credential.expires_at > clock_timestamp())
		  AND ('realtime:create' = ANY(credential.actions) OR 'project:admin' = ANY(credential.actions))
		  AND EXISTS (
		      SELECT 1
		      FROM project_membership_actions AS membership_action
		      WHERE membership_action.organization_id = membership.organization_id
		        AND membership_action.project_id = membership.project_id
		        AND membership_action.principal_id = membership.principal_id
		        AND membership_action.revoked_at IS NULL
		        AND membership_action.action IN ('realtime:create', 'project:admin')
		  )
		  AND (
		      ($10 = '' AND $11::bigint = 0)
		      OR (reservation.id IS NOT NULL
		          AND reservation.state = 'held'
		          AND reservation.requested_nanos = $11::bigint
		          AND reservation.expires_at > $12::timestamptz)
		  )
		RETURNING `+recordColumns, claims.JTI, claims.Kind, claims.OrganizationID, claims.ProjectID,
		claims.PrincipalID, claims.CredentialID, claims.Provider, claims.Model,
		claims.ProviderRevision, claims.BudgetReservationID,
		claims.BudgetReservationNanos, claims.ExpiresAt.UTC())
	record, err := scanRecord(row)
	if err == nil {
		return record, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrInvalid
	}
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) && postgresError.Code == "23505" {
		return Record{}, ErrConflict
	}
	return Record{}, fmt.Errorf("issue durable session capability: %w", err)
}

// Claim is the replica-safe replay boundary. Exactly one caller can move a JTI
// from issued to active and receive the unique fencing token used by every
// subsequent terminal transition.
func (repository *Repository) Claim(ctx context.Context, claims Claims) (Claim, error) {
	if err := claims.validate(); err != nil {
		return Claim{}, err
	}
	fencingToken := uuid.New().String()
	var claim Claim
	err := repository.pool.QueryRow(ctx, `
		UPDATE realtime_session_claims AS session
		SET state = 'active', fencing_token = $13::uuid,
		    activated_at = clock_timestamp(), version = version + 1
		WHERE session.jti = $1
		  AND session.kind = $2
		  AND session.organization_id = $3::uuid
		  AND session.project_id = $4::uuid
		  AND session.principal_id = $5::uuid
		  AND session.credential_id = $6
		  AND session.provider = $7
		  AND session.model = $8
		  AND session.provider_revision = $9
		  AND COALESCE(session.budget_reservation_id::text, '') = $10
		  AND session.budget_reservation_nanos = $11
		  AND session.expires_at = $12
		  AND session.state = 'issued'
		  AND session.expires_at > clock_timestamp()
		  AND EXISTS (
		      SELECT 1
		      FROM api_key_credentials AS credential
		      JOIN project_memberships AS membership
		        ON membership.organization_id = credential.organization_id
		       AND membership.project_id = credential.project_id
		       AND membership.principal_id = credential.principal_id
		      JOIN organizations AS organization
		        ON organization.id = membership.organization_id
		       AND organization.state = 'active'
		      JOIN projects AS project
		        ON project.organization_id = membership.organization_id
		       AND project.id = membership.project_id
		       AND project.state = 'active'
		      JOIN principals AS principal
		        ON principal.organization_id = membership.organization_id
		       AND principal.id = membership.principal_id
		       AND principal.state = 'active'
		      WHERE credential.id = session.credential_id
		        AND credential.revoked_at IS NULL
		        AND (credential.expires_at IS NULL OR credential.expires_at > clock_timestamp())
		        AND membership.state = 'active'
		        AND ('realtime:create' = ANY(credential.actions) OR 'project:admin' = ANY(credential.actions))
		        AND EXISTS (
		            SELECT 1
		            FROM project_membership_actions AS membership_action
		            WHERE membership_action.organization_id = membership.organization_id
		              AND membership_action.project_id = membership.project_id
		              AND membership_action.principal_id = membership.principal_id
		              AND membership_action.revoked_at IS NULL
		              AND membership_action.action IN ('realtime:create', 'project:admin')
		        )
		  )
		RETURNING session.jti, session.project_id::text, session.fencing_token::text
	`, claims.JTI, claims.Kind, claims.OrganizationID, claims.ProjectID,
		claims.PrincipalID, claims.CredentialID, claims.Provider, claims.Model,
		claims.ProviderRevision, claims.BudgetReservationID,
		claims.BudgetReservationNanos, claims.ExpiresAt.UTC(), fencingToken).
		Scan(&claim.JTI, &claim.ProjectID, &claim.FencingToken)
	if err == nil {
		return claim, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Claim{}, fmt.Errorf("claim durable session capability: %w", err)
	}

	var state State
	var expiresAt time.Time
	err = repository.pool.QueryRow(ctx, `
		SELECT state, expires_at
		FROM realtime_session_claims
		WHERE jti = $1 AND project_id = $2::uuid
	`, claims.JTI, claims.ProjectID).Scan(&state, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Claim{}, ErrNotFound
	}
	if err != nil {
		return Claim{}, fmt.Errorf("inspect durable session claim rejection: %w", err)
	}
	if !expiresAt.After(time.Now().UTC()) {
		return Claim{}, ErrExpired
	}
	if state != StateIssued {
		return Claim{}, ErrAlreadyClaimed
	}
	// The JTI exists and is issued but another immutable claim or the current
	// credential authority did not match. Do not reveal which claim failed.
	return Claim{}, ErrNotFound
}

func (repository *Repository) FailPreConnect(ctx context.Context, claim Claim) (Record, error) {
	return repository.finalize(ctx, claim, StateFailed, TerminalReleased, 0)
}

func (repository *Repository) FailAfterConnect(ctx context.Context, claim Claim, actualNanos int64) (Record, error) {
	if actualNanos < 0 {
		return Record{}, ErrInvalid
	}
	return repository.finalize(ctx, claim, StateFailed, TerminalSettled, actualNanos)
}

func (repository *Repository) Complete(ctx context.Context, claim Claim, actualNanos int64) (Record, error) {
	if actualNanos < 0 {
		return Record{}, ErrInvalid
	}
	return repository.finalize(ctx, claim, StateCompleted, TerminalSettled, actualNanos)
}

func (repository *Repository) finalize(
	ctx context.Context,
	claim Claim,
	target State,
	action TerminalAction,
	actualNanos int64,
) (Record, error) {
	if claim.JTI == "" || claim.ProjectID == "" || claim.FencingToken == "" {
		return Record{}, ErrInvalid
	}
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Record{}, fmt.Errorf("begin durable session finalization: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	record, err := scanRecord(tx.QueryRow(ctx, `
		SELECT `+recordColumns+`
		FROM realtime_session_claims
		WHERE jti = $1 AND project_id = $2::uuid
		FOR UPDATE
	`, claim.JTI, claim.ProjectID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("load durable session claim: %w", err)
	}
	if record.FencingToken != claim.FencingToken {
		return Record{}, ErrConflict
	}
	if record.State == target {
		if record.TerminalAction != action || action == TerminalSettled && *record.ActualNanos != actualNanos {
			return Record{}, ErrConflict
		}
		record.Replayed = true
		return record, nil
	}
	if record.State != StateActive {
		return Record{}, ErrConflict
	}
	switch {
	case record.BudgetReservationID == "":
		if actualNanos != 0 {
			return Record{}, ErrInvalid
		}
	case action == TerminalSettled:
		_, err = repository.budgets.FinalizeTx(ctx, tx, record.ProjectID, record.BudgetReservationID, budget.ReservationSettled, actualNanos)
	default:
		_, err = repository.budgets.FinalizeTx(ctx, tx, record.ProjectID, record.BudgetReservationID, budget.ReservationReleased, 0)
	}
	if err != nil {
		return Record{}, fmt.Errorf("finalize durable session budget: %w", err)
	}

	var actual *int64
	if action == TerminalSettled {
		actual = &actualNanos
	}
	record, err = scanRecord(tx.QueryRow(ctx, endSQL, claim.JTI, target, action, actual))
	if err != nil {
		return Record{}, fmt.Errorf("write durable session final state: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Record{}, fmt.Errorf("commit durable session finalization: %w", err)
	}
	return record, nil
}

// endSQL ends a session that the transaction has locked.
const endSQL = `
	UPDATE realtime_session_claims
	SET state = $2, terminal_action = $3, actual_nanos = $4, terminal_at = clock_timestamp(), version = version + 1
	WHERE jti = $1
	RETURNING ` + recordColumns

// abandoned selects sessions whose owner is gone. The gateway ends a live
// session exactly at its expiry and then reports the real cost, so an active
// session gets time for that before it is charged in full.
const abandoned = `(
	state = 'issued' AND expires_at <= clock_timestamp()
	OR state = 'active' AND expires_at <= clock_timestamp() - interval '2 minutes'
)`

// RecoverExpired ends every abandoned session, batch by batch. A session that
// reached the provider is charged its full reservation, because its usage was
// lost with the gateway; any other session gives the reservation back.
func (repository *Repository) RecoverExpired(ctx context.Context, batch int) (int, error) {
	return backlog.Each(ctx, batch, repository.listAbandoned, repository.recover)
}

func (repository *Repository) listAbandoned(ctx context.Context, skip []string, limit int) ([]string, error) {
	rows, err := repository.pool.Query(ctx, `
		SELECT jti FROM realtime_session_claims
		WHERE `+abandoned+` AND jti <> ALL($1::text[])
		ORDER BY expires_at, jti
		LIMIT $2
	`, skip, limit)
	if err != nil {
		return nil, fmt.Errorf("list abandoned durable sessions: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read abandoned durable sessions: %w", err)
	}
	return ids, nil
}

func (repository *Repository) recover(ctx context.Context, jti string) error {
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin durable session recovery: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	record, err := scanRecord(tx.QueryRow(ctx, `
		SELECT `+recordColumns+` FROM realtime_session_claims
		WHERE jti = $1 AND `+abandoned+`
		FOR UPDATE
	`, jti))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock abandoned durable session: %w", err)
	}
	action, actual := TerminalReleased, (*int64)(nil)
	if record.BudgetReservationID != "" {
		var dispatched bool
		if err := tx.QueryRow(ctx, `
			SELECT dispatched_at IS NOT NULL
			FROM hard_budget_reservations
			WHERE project_id = $1::uuid AND id = $2::uuid
			FOR UPDATE
		`, record.ProjectID, record.BudgetReservationID).Scan(&dispatched); err != nil {
			return fmt.Errorf("read the dispatch state of an abandoned durable session: %w", err)
		}
		target, amount := budget.ReservationReleased, int64(0)
		if dispatched {
			action, actual = TerminalSettled, &record.BudgetReservationNanos
			target, amount = budget.ReservationSettled, record.BudgetReservationNanos
		}
		if _, err := repository.budgets.FinalizeTx(ctx, tx, record.ProjectID, record.BudgetReservationID, target, amount); err != nil {
			return fmt.Errorf("finalize the budget of an abandoned durable session: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, endSQL, jti, StateExpired, action, actual); err != nil {
		return fmt.Errorf("end abandoned durable session: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit durable session recovery: %w", err)
	}
	return nil
}

// PurgeTerminal deletes sessions that ended before the given time, batch by
// batch.
func (repository *Repository) PurgeTerminal(ctx context.Context, before time.Time, batch int) (int64, error) {
	return backlog.Drain(ctx, batch, func(ctx context.Context, limit int) (int64, error) {
		result, err := repository.pool.Exec(ctx, `
			DELETE FROM realtime_session_claims
			WHERE jti IN (
				SELECT jti FROM realtime_session_claims
				WHERE terminal_at < $1
				ORDER BY terminal_at
				LIMIT $2
				FOR UPDATE SKIP LOCKED
			)
		`, before.UTC(), limit)
		if err != nil {
			return 0, fmt.Errorf("purge terminal durable sessions: %w", err)
		}
		return result.RowsAffected(), nil
	})
}

func scanRecord(row pgx.Row) (Record, error) {
	var record Record
	err := row.Scan(
		&record.JTI, &record.Kind, &record.OrganizationID, &record.ProjectID, &record.PrincipalID, &record.CredentialID,
		&record.Provider, &record.Model, &record.ProviderRevision,
		&record.BudgetReservationID, &record.BudgetReservationNanos,
		&record.State, &record.FencingToken, &record.TerminalAction, &record.ActualNanos,
		&record.CreatedAt, &record.ExpiresAt, &record.ActivatedAt, &record.TerminalAt, &record.Version,
	)
	return record, err
}
