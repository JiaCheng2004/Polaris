package sqlstore

import (
	"context"
	"database/sql"
)

// Common has the methods whose SQL both databases understand: the evaluation control
// plane, its idempotency keys, and the reports of usage and audit events.
type Common struct {
	db  *sql.DB
	day string
}

// NewCommon needs the expression for the day of the column created_at in UTC, such as
// 2026-07-11. It is the only one that the databases do not share.
func NewCommon(db *sql.DB, day string) Common { return Common{db, day} }

// Ping checks the connection.
func (c Common) Ping(ctx context.Context) error { return c.db.PingContext(ctx) }

// Close closes the connections that the store opened.
func (c Common) Close() error { return c.db.Close() }
