package budget

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/durable/backlog"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const reservationColumns = `
	reservation.id::text, reservation.organization_id::text, reservation.project_id::text,
	reservation.state, reservation.requested_nanos, reservation.actual_nanos,
	reservation.expires_at, reservation.dispatched_at`

// reserveSQL writes nothing when a budget has no room, which is the usual
// reason for a refusal. It decides from a snapshot; two concurrent reservations
// that both saw enough room are separated by the CHECK constraints of
// hard_budget_windows, which make the whole statement fail.
const reserveSQL = `
	WITH policy AS (
		SELECT policy.id, policy.limit_nanos, bounds.window_start, bounds.window_end,
		       policy.limit_nanos - COALESCE(usage_window.spent_nanos + usage_window.reserved_nanos, 0) AS available_nanos
		FROM hard_budget_policies AS policy
		CROSS JOIN (SELECT now() AT TIME ZONE 'UTC' AS utc) AS moment` + windowBounds + `
		WHERE policy.organization_id = $2::uuid AND policy.project_id = $3::uuid AND policy.state = 'active'
	), decision AS (
		SELECT count(*) AS policies, COALESCE(min(available_nanos) >= $4::bigint, false) AS admitted
		FROM policy
	), reservation AS (
		INSERT INTO hard_budget_reservations (id, organization_id, project_id, state, requested_nanos, expires_at)
		SELECT $1::uuid, $2::uuid, $3::uuid, 'held', $4::bigint,
		       clock_timestamp() + $5::bigint * interval '1 microsecond'
		FROM decision
		WHERE decision.admitted
		RETURNING expires_at
	), held AS (
		INSERT INTO hard_budget_windows AS usage_window (
			project_id, budget_id, window_start, window_end, limit_nanos, reserved_nanos
		)
		SELECT $3::uuid, policy.id, policy.window_start, policy.window_end, policy.limit_nanos, $4::bigint
		FROM policy, decision
		WHERE decision.admitted
		ORDER BY policy.id
		ON CONFLICT (project_id, budget_id, window_start) DO UPDATE
		SET limit_nanos = EXCLUDED.limit_nanos,
		    reserved_nanos = usage_window.reserved_nanos + EXCLUDED.reserved_nanos,
		    version = usage_window.version + 1
		RETURNING usage_window.budget_id, usage_window.window_start
	), line AS (
		INSERT INTO hard_budget_reservation_lines (project_id, reservation_id, budget_id, window_start, reserved_nanos)
		SELECT $3::uuid, $1::uuid, held.budget_id, held.window_start, $4::bigint
		FROM held
	)
	SELECT decision.policies, (SELECT expires_at FROM reservation)
	FROM decision`

// Reserve holds an amount against every active budget of the project, or
// against none of them. It returns ErrNoActivePolicy when spending is not
// limited and ErrBudgetExceeded when one budget has no room.
func (repository *Repository) Reserve(ctx context.Context, command ReserveCommand) (Reservation, error) {
	return reserve(ctx, repository.pool, command)
}

func reserve(ctx context.Context, database rowQuerier, command ReserveCommand) (Reservation, error) {
	if err := command.validate(); err != nil {
		return Reservation{}, err
	}
	var policies int
	var expiresAt *time.Time
	err := database.QueryRow(ctx, reserveSQL,
		command.ID, command.OrganizationID, command.ProjectID, command.AmountNanos, command.HoldDuration.Microseconds(),
	).Scan(&policies, &expiresAt)
	switch {
	case violatesWindowLimit(err):
		return Reservation{}, ErrBudgetExceeded
	case err != nil:
		return Reservation{}, writeError("reserve hard budget", err)
	case policies == 0:
		return Reservation{}, ErrNoActivePolicy
	case expiresAt == nil:
		return Reservation{}, ErrBudgetExceeded
	}
	return Reservation{
		ID: command.ID, OrganizationID: command.OrganizationID, ProjectID: command.ProjectID,
		State: ReservationHeld, RequestedNanos: command.AmountNanos, ExpiresAt: *expiresAt,
	}, nil
}

// MarkDispatched records that provider work may have become billable. It must
// return before the provider is called.
func (repository *Repository) MarkDispatched(ctx context.Context, projectID, reservationID string) (Reservation, error) {
	reservation, err := scanReservation(repository.pool.QueryRow(ctx, `
		UPDATE hard_budget_reservations AS reservation
		SET dispatched_at = clock_timestamp(), version = version + 1
		WHERE project_id = $1::uuid AND id = $2::uuid AND state = 'held' AND dispatched_at IS NULL
		RETURNING `+reservationColumns, projectID, reservationID))
	if err == nil {
		return reservation, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Reservation{}, fmt.Errorf("mark hard budget reservation dispatched: %w", err)
	}
	reservation, err = loadReservation(ctx, repository.pool, projectID, reservationID)
	if err != nil {
		return Reservation{}, err
	}
	if reservation.State != ReservationHeld {
		return Reservation{}, ErrConflict
	}
	reservation.Replayed = true
	return reservation, nil
}

// Settle replaces the held amount by what the operation really cost. A budget
// without room for a cost beyond that amount is used up.
func (repository *Repository) Settle(ctx context.Context, projectID, reservationID string, actualNanos int64) (Reservation, error) {
	return finalize(ctx, repository.pool, projectID, reservationID, ReservationSettled, actualNanos)
}

// Charge books an amount that a project has already spent. Like Reserve it either
// books it against every active budget, or against none of them and returns
// ErrNoActivePolicy or ErrBudgetExceeded. A charge that is repeated with its ID,
// because the answer was lost, is booked once.
func (repository *Repository) Charge(ctx context.Context, id, organizationID, projectID string, nanos int64) error {
	command := ReserveCommand{
		ID: id, OrganizationID: organizationID, ProjectID: projectID,
		AmountNanos: nanos, HoldDuration: time.Minute,
	}
	err := pgx.BeginFunc(ctx, repository.pool, func(tx pgx.Tx) error {
		if _, err := reserve(ctx, tx, command); err != nil {
			return err
		}
		_, err := finalize(ctx, tx, projectID, id, ReservationSettled, nanos)
		return err
	})
	if errors.Is(err, ErrConflict) {
		_, err = repository.Settle(ctx, projectID, id, nanos)
	}
	return err
}

// Release gives the held amount back. It is refused once the reservation was
// marked as dispatched.
func (repository *Repository) Release(ctx context.Context, projectID, reservationID string) (Reservation, error) {
	return finalize(ctx, repository.pool, projectID, reservationID, ReservationReleased, 0)
}

// FinalizeTx settles or releases a reservation in a transaction of the caller,
// so that another record can change its state together with the budget.
func (repository *Repository) FinalizeTx(
	ctx context.Context,
	tx pgx.Tx,
	projectID string,
	reservationID string,
	target ReservationState,
	actualNanos int64,
) (Reservation, error) {
	if tx == nil {
		return Reservation{}, errors.New("hard budget transaction is required")
	}
	return finalize(ctx, tx, projectID, reservationID, target, actualNanos)
}

// bookFinalized continues a statement whose first CTE, "finalized", moves
// reservations out of the held state. It returns their amounts to the windows
// and books what was spent, up to the limit of each, which may have been raised
// since the reservation. Windows are locked in one order, so that concurrent
// statements cannot deadlock.
const bookFinalized = `
	), total AS (
		SELECT line.project_id, line.budget_id, line.window_start,
		       sum(line.reserved_nanos)::bigint AS reserved_nanos,
		       COALESCE(sum(finalized.actual_nanos), 0)::bigint AS spent_nanos
		FROM finalized
		JOIN hard_budget_reservation_lines AS line ON line.reservation_id = finalized.id::uuid
		GROUP BY line.project_id, line.budget_id, line.window_start
	), locked AS (
		SELECT total.*, greatest(usage_window.limit_nanos, policy.limit_nanos) AS limit_nanos
		FROM hard_budget_windows AS usage_window
		JOIN total USING (project_id, budget_id, window_start)
		JOIN hard_budget_policies AS policy ON policy.project_id = total.project_id AND policy.id = total.budget_id
		ORDER BY budget_id, window_start
		FOR NO KEY UPDATE OF usage_window
	), booked AS (
		UPDATE hard_budget_windows AS usage_window
		SET limit_nanos = locked.limit_nanos,
		    reserved_nanos = usage_window.reserved_nanos - locked.reserved_nanos,
		    spent_nanos = usage_window.spent_nanos + least(locked.spent_nanos,
		        locked.limit_nanos - usage_window.spent_nanos - usage_window.reserved_nanos + locked.reserved_nanos),
		    version = usage_window.version + 1
		FROM locked
		WHERE usage_window.project_id = locked.project_id AND usage_window.budget_id = locked.budget_id
		  AND usage_window.window_start = locked.window_start
	)
	SELECT * FROM finalized`

const settleSQL = `
	WITH finalized AS (
		UPDATE hard_budget_reservations AS reservation
		SET state = 'settled', actual_nanos = $3::bigint, settled_at = clock_timestamp(), version = version + 1
		WHERE project_id = $1::uuid AND id = $2::uuid AND state = 'held'
		RETURNING ` + reservationColumns + bookFinalized

const releaseSQL = `
	WITH finalized AS (
		UPDATE hard_budget_reservations AS reservation
		SET state = 'released', released_at = clock_timestamp(), version = version + 1
		WHERE project_id = $1::uuid AND id = $2::uuid AND state = 'held' AND dispatched_at IS NULL
		RETURNING ` + reservationColumns + bookFinalized

const expireSQL = `
	WITH finalized AS (
		UPDATE hard_budget_reservations AS reservation
		SET state = CASE WHEN dispatched_at IS NULL THEN 'released' ELSE 'settled' END,
		    actual_nanos = CASE WHEN dispatched_at IS NOT NULL THEN requested_nanos END,
		    settled_at = CASE WHEN dispatched_at IS NOT NULL THEN clock_timestamp() END,
		    released_at = CASE WHEN dispatched_at IS NULL THEN clock_timestamp() END,
		    version = version + 1
		WHERE id = $1::uuid AND ` + expiredReservation + `
		RETURNING ` + reservationColumns + bookFinalized

// expiredReservation leaves out the reservation of a live realtime session,
// which is finalized together with the session.
const expiredReservation = `
	reservation.state = 'held' AND reservation.expires_at <= clock_timestamp()
	AND NOT EXISTS (
		SELECT 1 FROM realtime_session_claims AS session
		WHERE session.project_id = reservation.project_id
		  AND session.budget_reservation_id = reservation.id
		  AND session.state IN ('issued', 'active')
	)`

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func finalize(
	ctx context.Context,
	database rowQuerier,
	projectID string,
	reservationID string,
	target ReservationState,
	actualNanos int64,
) (Reservation, error) {
	if actualNanos < 0 || target == ReservationReleased && actualNanos != 0 {
		return Reservation{}, ErrInvalidAmount
	}
	var row pgx.Row
	switch target {
	case ReservationSettled:
		row = database.QueryRow(ctx, settleSQL, projectID, reservationID, actualNanos)
	case ReservationReleased:
		row = database.QueryRow(ctx, releaseSQL, projectID, reservationID)
	default:
		return Reservation{}, errors.New("hard budget final state is invalid")
	}
	reservation, err := scanReservation(row)
	if err == nil {
		return reservation, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Reservation{}, fmt.Errorf("finalize hard budget reservation as %s: %w", target, err)
	}

	reservation, err = loadReservation(ctx, database, projectID, reservationID)
	if err != nil {
		return Reservation{}, err
	}
	if reservation.State != target || target == ReservationSettled && *reservation.ActualNanos != actualNanos {
		return Reservation{}, ErrConflict
	}
	reservation.Replayed = true
	return reservation, nil
}

// FinalizeExpired finalizes every reservation whose owner is gone, batch by
// batch. It charges a dispatched reservation in full, because its provider call
// may have been billed, and releases one that never left the gateway.
func (repository *Repository) FinalizeExpired(ctx context.Context, batch int) (int, error) {
	return backlog.Each(ctx, batch, repository.listExpired, repository.finalizeExpired)
}

func (repository *Repository) listExpired(ctx context.Context, skip []string, limit int) ([]string, error) {
	rows, err := repository.pool.Query(ctx, `
		SELECT reservation.id::text
		FROM hard_budget_reservations AS reservation
		WHERE `+expiredReservation+` AND reservation.id <> ALL($1::uuid[])
		ORDER BY reservation.expires_at, reservation.id
		LIMIT $2
	`, skip, limit)
	if err != nil {
		return nil, fmt.Errorf("list expired hard budget reservations: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read expired hard budget reservations: %w", err)
	}
	return ids, nil
}

func (repository *Repository) finalizeExpired(ctx context.Context, id string) error {
	_, err := scanReservation(repository.pool.QueryRow(ctx, expireSQL, id))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("finalize expired hard budget reservation: %w", err)
	}
	return nil
}

// PurgeFinished deletes settled and released reservations that expired before
// the given time, batch by batch. The windows keep the totals. A reservation
// stays as long as a realtime session refers to it.
func (repository *Repository) PurgeFinished(ctx context.Context, before time.Time, batch int) (int64, error) {
	return backlog.Drain(ctx, batch, func(ctx context.Context, limit int) (int64, error) {
		result, err := repository.pool.Exec(ctx, `
			WITH finished AS (
				SELECT reservation.id
				FROM hard_budget_reservations AS reservation
				WHERE reservation.state <> 'held' AND reservation.expires_at < $1
				  AND NOT EXISTS (
				      SELECT 1 FROM realtime_session_claims AS session
				      WHERE session.project_id = reservation.project_id
				        AND session.budget_reservation_id = reservation.id
				  )
				ORDER BY reservation.expires_at
				LIMIT $2
				FOR UPDATE SKIP LOCKED
			), line AS (
				DELETE FROM hard_budget_reservation_lines
				WHERE reservation_id IN (SELECT id FROM finished)
			)
			DELETE FROM hard_budget_reservations WHERE id IN (SELECT id FROM finished)
		`, before.UTC(), limit)
		if err != nil {
			return 0, fmt.Errorf("purge finished hard budget reservations: %w", err)
		}
		return result.RowsAffected(), nil
	})
}

func loadReservation(ctx context.Context, database rowQuerier, projectID, reservationID string) (Reservation, error) {
	reservation, err := scanReservation(database.QueryRow(ctx, `
		SELECT `+reservationColumns+`
		FROM hard_budget_reservations AS reservation
		WHERE project_id = $1::uuid AND id = $2::uuid
	`, projectID, reservationID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Reservation{}, ErrNotFound
	}
	if err != nil {
		return Reservation{}, fmt.Errorf("load hard budget reservation: %w", err)
	}
	return reservation, nil
}

func scanReservation(row pgx.Row) (Reservation, error) {
	var reservation Reservation
	err := row.Scan(
		&reservation.ID, &reservation.OrganizationID, &reservation.ProjectID,
		&reservation.State, &reservation.RequestedNanos, &reservation.ActualNanos,
		&reservation.ExpiresAt, &reservation.DispatchedAt,
	)
	return reservation, err
}

func violatesWindowLimit(err error) bool {
	var databaseError *pgconn.PgError
	return errors.As(err, &databaseError) && databaseError.Code == "23514" && databaseError.TableName == "hard_budget_windows"
}

func writeError(operation string, err error) error {
	var databaseError *pgconn.PgError
	if errors.As(err, &databaseError) && databaseError.Code == "23505" {
		return fmt.Errorf("%s: %w: %w", operation, ErrConflict, err)
	}
	return fmt.Errorf("%s: %w", operation, err)
}
