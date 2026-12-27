// Package sqlstore holds what the PostgreSQL and SQLite stores share: running a
// query, reading rows, deciding about uploads and provider files, and the
// statements that are the same for both.
package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

// DB is a database or a transaction.
type DB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Row is a single row, or the current one of many.
type Row interface {
	Scan(dest ...any) error
}

// InTx runs work in a transaction and commits when work succeeds.
func InTx(ctx context.Context, db *sql.DB, work func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := work(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

// Exec runs a statement and returns the number of rows that it changed. The
// action names the statement in errors.
func Exec(ctx context.Context, db DB, action, statement string, args ...any) (int64, error) {
	result, err := db.ExecContext(ctx, statement, args...)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", action, err)
	}
	return result.RowsAffected()
}

// ExecOne is Exec for a statement that must change a row. It returns
// store.ErrNotFound if there was none.
func ExecOne(ctx context.Context, db DB, action, statement string, args ...any) error {
	changed, err := Exec(ctx, db, action, statement, args...)
	if err == nil && changed == 0 {
		return store.ErrNotFound
	}
	return err
}

// Insert adds a row. It returns store.ErrConflict if there is one with the same unique
// values already.
func Insert(ctx context.Context, db DB, action, statement string, args ...any) error {
	added, err := Exec(ctx, db, action, statement+" ON CONFLICT DO NOTHING", args...)
	if err == nil && added == 0 {
		return store.ErrConflict
	}
	return err
}

// Get reads one row. It returns store.ErrNotFound if there is none.
func Get[T any](ctx context.Context, db DB, action string, scan func(Row) (T, error), query string, args ...any) (*T, error) {
	value, err := scan(db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", action, err)
	}
	return &value, nil
}

// Find is Get for a row that may be missing. It returns nil without one.
func Find[T any](ctx context.Context, db DB, action string, scan func(Row) (T, error), query string, args ...any) (*T, error) {
	value, err := Get(ctx, db, action, scan, query, args...)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return value, err
}

// List reads all rows.
func List[T any](ctx context.Context, db DB, action string, scan func(Row) (T, error), query string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", action, err)
	}
	defer func() { _ = rows.Close() }()
	var values []T
	for rows.Next() {
		value, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", action, err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", action, err)
	}
	return values, nil
}

// Scalar reads a row with a single column.
func Scalar[T any](row Row) (value T, err error) {
	err = row.Scan(&value)
	return value, err
}

// Filter collects the optional conditions of a query with their values.
type Filter struct {
	Args       []any
	conditions []string
}

// Add appends a condition. Each %s in it stands for the next value.
func (filter *Filter) Add(condition string, values ...any) {
	placeholders := make([]any, len(values))
	for index, value := range values {
		placeholders[index] = filter.Bind(value)
	}
	filter.conditions = append(filter.conditions, fmt.Sprintf(condition, placeholders...))
}

// Bind adds a value and returns its placeholder. Both drivers accept $1.
func (filter *Filter) Bind(value any) string {
	filter.Args = append(filter.Args, value)
	return "$" + strconv.Itoa(len(filter.Args))
}

// Where returns the WHERE clause, which is empty without conditions.
func (filter *Filter) Where() string {
	if len(filter.conditions) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(filter.conditions, " AND ")
}

// FilePage returns the size of a page of files.
func FilePage(limit int) int { return pageSize(limit, 100, 1000) }

// AuditPage returns the size of a page of audit events. Handlers ask for one row
// more than they show, to learn whether there is another page.
func AuditPage(limit int) int { return pageSize(limit, 26, 101) }

func pageSize(limit, standard, maximum int) int {
	if limit <= 0 || limit > maximum {
		return standard
	}
	return limit
}

// CheckLimit refuses batch sizes that a caller cannot have meant.
func CheckLimit(limit int) error {
	if limit < 1 || limit > store.MaxPurgeBatch {
		return fmt.Errorf("batch limit must be between 1 and %d", store.MaxPurgeBatch)
	}
	return nil
}
