// Package sqlite keeps files, telemetry, and the evaluation control plane in a
// SQLite database.
package sqlite

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/internal/sqlstore"
	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Store implements store.Store.
type Store struct {
	sqlstore.Common
	db *sql.DB
}

var _ store.Store = (*Store)(nil)

// New opens the database file and creates it if necessary.
func New(cfg config.StoreConfig) (*Store, error) {
	db, err := sql.Open("sqlite", connectionString(cfg.DSN))
	if err != nil {
		return nil, fmt.Errorf("open sqlite store: %w", err)
	}
	db.SetMaxOpenConns(cfg.MaxConnections)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open sqlite store: %w", err)
	}
	// Instants are stored as text in UTC that begins with the date.
	return &Store{sqlstore.NewCommon(db, `substr(created_at, 1, 10)`), db}, nil
}

// connectionString adds the settings that SQLite keeps for each connection. A
// transaction takes the write lock when it begins, because SQLite refuses the
// lock to a transaction that has read before another connection wrote.
func connectionString(dsn string) string {
	const settings = "_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"
	path, options, _ := strings.Cut(dsn, "?")
	return path + "?" + strings.TrimSuffix(settings+"&"+options, "&")
}

//go:embed schema.sql
var schema string

// addedColumns are the columns that tables of earlier versions do not have.
var addedColumns = []struct{ table, column, definition string }{
	{"budgets", "limit_file_bytes", "INTEGER NOT NULL DEFAULT 0"},
	{"budgets", "limit_file_count", "INTEGER NOT NULL DEFAULT 0"},
	{"request_logs", "project_id", "TEXT"},
	{"request_logs", "interface_family", "TEXT"},
	{"request_logs", "token_source", "TEXT"},
	{"request_logs", "cache_status", "TEXT"},
	{"request_logs", "fallback_model", "TEXT"},
	{"request_logs", "trace_id", "TEXT"},
	{"request_logs", "toolset", "TEXT"},
	{"request_logs", "mcp_binding", "TEXT"},
	{"request_logs", "cost_source", "TEXT"},
	{"request_logs", "cached_input_tokens", "INTEGER NOT NULL DEFAULT 0"},
	{"request_logs", "cache_write_5m_tokens", "INTEGER NOT NULL DEFAULT 0"},
	{"request_logs", "cache_write_1h_tokens", "INTEGER NOT NULL DEFAULT 0"},
	{"audit_events", "request_id", "TEXT NOT NULL DEFAULT ''"},
	{"files", "blob_namespace", "TEXT NOT NULL DEFAULT ''"},
	{"files", "lifecycle_state", "TEXT NOT NULL DEFAULT 'active'"},
	{"file_upload_claims", "lease_token", "INTEGER NOT NULL DEFAULT 1"},
	{"file_cleanup_tasks", "provider_expires_at", "TIMESTAMP"},
}

// Migrate creates the tables, or adds what an earlier version did not have.
func (s *Store) Migrate(ctx context.Context) error {
	return sqlstore.InTx(ctx, s.db, func(tx *sql.Tx) error {
		for _, added := range addedColumns {
			if _, err := addColumn(ctx, tx, added.table, added.column, added.definition); err != nil {
				return err
			}
		}
		if err := convertCosts(ctx, tx); err != nil {
			return err
		}
		if err := setUnscopedHandlesAside(ctx, tx); err != nil {
			return err
		}
		if err := dropFileAddresses(ctx, tx); err != nil {
			return err
		}
		_, err := sqlstore.Exec(ctx, tx, "create tables", schema)
		return err
	})
}

// addColumn adds a column to a table that exists without it.
func addColumn(ctx context.Context, tx *sql.Tx, table, column, definition string) (bool, error) {
	missing, err := lacksColumn(ctx, tx, table, column)
	if err != nil || !missing {
		return false, err
	}
	_, err = sqlstore.Exec(ctx, tx, "add column "+table+"."+column, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+definition)
	return err == nil, err
}

func lacksColumn(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	columns, err := columnsOf(ctx, tx, table)
	return len(columns) > 0 && !slices.Contains(columns, column), err
}

// columnsOf returns nothing for a table that does not exist.
func columnsOf(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	return sqlstore.List(ctx, tx, "read columns", sqlstore.Scalar[string], `SELECT name FROM pragma_table_info($1)`, table)
}

// dropFileAddresses removes where files came from. Such an address can be signed, so
// that whoever reads it can fetch the file.
func dropFileAddresses(ctx context.Context, tx *sql.Tx) error {
	columns, err := columnsOf(ctx, tx, "files")
	if err != nil || !slices.Contains(columns, "origin_url") {
		return err
	}
	_, err = sqlstore.Exec(ctx, tx, "drop file addresses", `ALTER TABLE files DROP COLUMN origin_url`)
	return err
}

// convertCosts replaces the floating-point cost of earlier versions.
func convertCosts(ctx context.Context, tx *sql.Tx) error {
	added, err := addColumn(ctx, tx, "request_logs", "cost_nanos", "INTEGER NOT NULL DEFAULT 0")
	if err != nil || !added {
		return err
	}
	_, err = sqlstore.Exec(ctx, tx, "convert costs", `
		UPDATE request_logs SET cost_nanos = CAST(ROUND(estimated_cost * 1000000000) AS INTEGER) WHERE estimated_cost > 0
	`)
	return err
}

// setUnscopedHandlesAside renames the provider handles of the first file schema.
// They do not name the account that holds the file, so nothing can use or delete
// it.
func setUnscopedHandlesAside(ctx context.Context, tx *sql.Tx) error {
	unscoped, err := lacksColumn(ctx, tx, "file_provider_handles", "provider_namespace")
	if err != nil || !unscoped {
		return err
	}
	_, err = sqlstore.Exec(ctx, tx, "rename unscoped provider handles",
		`ALTER TABLE file_provider_handles RENAME TO file_provider_handles_unscoped`)
	return err
}
