// Package postgres keeps files, telemetry, and the evaluation control plane in
// PostgreSQL.
package postgres

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/internal/sqlstore"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// Store implements store.Store.
type Store struct {
	sqlstore.Common
	db *sql.DB
}

func newStore(db *sql.DB) *Store {
	return &Store{sqlstore.NewCommon(db, `TO_CHAR(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD')`), db}
}

var _ store.Store = (*Store)(nil)

// New opens the evaluation store.
func New(cfg config.StoreConfig) (*Store, error) {
	connection, err := pgx.ParseConfig(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("open postgres store: %w", err)
	}
	// Some evaluation tables hold instants without a time zone, in UTC.
	connection.RuntimeParams["timezone"] = "UTC"
	db := stdlib.OpenDB(*connection)
	db.SetMaxOpenConns(cfg.MaxConnections)
	db.SetMaxIdleConns(max(1, min(cfg.MaxConnections, 4)))
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(time.Hour)
	return newStore(db), nil
}

// NewFromPool returns a store on the pool of the production repositories. The
// owner of the pool closes it; closing the store does not.
func NewFromPool(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, errors.New("postgres pool is required")
	}
	return newStore(stdlib.OpenDBFromPool(pool)), nil
}

//go:embed schema.sql
var schema string

// Migrate creates the evaluation tables, or adds what an earlier version did not
// have. The production tables belong to internal/durable/schema.
func (s *Store) Migrate(ctx context.Context) error {
	_, err := sqlstore.Exec(ctx, s.db, "create evaluation tables", schema)
	return err
}
