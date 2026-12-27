package budget

import (
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) (*Repository, error) {
	if pool == nil {
		return nil, errors.New("hard budget pool is required")
	}
	return &Repository{pool: pool}, nil
}

// windowBounds yields the window of "policy" that contains "moment.utc", a UTC
// timestamp without time zone. Reservation and reporting share it and must not
// depend on the time zone of the database session.
const windowBounds = `
	CROSS JOIN LATERAL (
		SELECT
			CASE policy.window_kind
				WHEN 'daily' THEN date_trunc('day', moment.utc) AT TIME ZONE 'UTC'
				WHEN 'monthly' THEN date_trunc('month', moment.utc) AT TIME ZONE 'UTC'
				ELSE policy.created_at
			END AS window_start,
			CASE policy.window_kind
				WHEN 'daily' THEN (date_trunc('day', moment.utc) + interval '1 day') AT TIME ZONE 'UTC'
				WHEN 'monthly' THEN (date_trunc('month', moment.utc) + interval '1 month') AT TIME ZONE 'UTC'
				ELSE '9999-12-31 00:00:00+00'::timestamptz
			END AS window_end
	) AS bounds
	LEFT JOIN hard_budget_windows AS usage_window
	  ON usage_window.project_id = policy.project_id AND usage_window.budget_id = policy.id
	 AND usage_window.window_start = bounds.window_start`
