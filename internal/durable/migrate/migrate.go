// Package migrate applies migrations to a PostgreSQL database, in order and under a lock, and
// refuses to go on if an applied one has changed or a later one is unknown.
package migrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	LedgerTable            = "polaris_schema_migrations"
	DefaultAdvisoryLockKey = int64(0x504f4c41524953)

	// Other instances may be serving requests. A migration gives up rather than block them.
	lockTimeout      = 5 * time.Second
	statementTimeout = 30 * time.Second
)

type Migration struct {
	Version int64
	Name    string
	Up      string
}

func (migration Migration) Checksum() [sha256.Size]byte {
	return sha256.Sum256([]byte(migration.Up))
}

type Runner struct {
	pool            *pgxpool.Pool
	advisoryLockKey int64
}

type Result struct {
	Applied        []int64
	CurrentVersion int64
}

// New returns a runner. Those with the same advisory lock key wait for each other.
func New(pool *pgxpool.Pool, advisoryLockKey int64) *Runner {
	return &Runner{pool: pool, advisoryLockKey: advisoryLockKey}
}

func Validate(migrations []Migration) error {
	var previous int64
	for index, migration := range migrations {
		if migration.Version <= 0 {
			return fmt.Errorf("migration at index %d has a non-positive version", index)
		}
		if index > 0 && migration.Version <= previous {
			return fmt.Errorf("migration versions must be strictly increasing: %d follows %d", migration.Version, previous)
		}
		if strings.TrimSpace(migration.Name) == "" {
			return fmt.Errorf("migration %d has an empty name", migration.Version)
		}
		if strings.TrimSpace(migration.Up) == "" {
			return fmt.Errorf("migration %d has empty SQL", migration.Version)
		}
		previous = migration.Version
	}
	return nil
}

func (runner *Runner) Run(ctx context.Context, migrations []Migration) (Result, error) {
	if err := Validate(migrations); err != nil {
		return Result{}, err
	}
	conn, err := runner.pool.Acquire(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("acquire migration connection: %w", err)
	}
	locked := false
	defer func() {
		if locked {
			releaseAdvisoryLock(conn, runner.advisoryLockKey)
			return
		}
		conn.Release()
	}()

	if err := runner.acquireAdvisoryLock(ctx, conn); err != nil {
		return Result{}, err
	}
	locked = true
	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS polaris_schema_migrations (
			version BIGINT PRIMARY KEY,
			name TEXT NOT NULL,
			checksum BYTEA NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
		)
	`); err != nil {
		return Result{}, fmt.Errorf("ensure migration ledger: %w", err)
	}

	applied, err := loadApplied(ctx, conn)
	if err != nil {
		return Result{}, err
	}
	if err := validateApplied(migrations, applied); err != nil {
		return Result{}, err
	}

	result := Result{Applied: make([]int64, 0, len(migrations))}
	for _, migration := range migrations {
		if _, ok := applied[migration.Version]; ok {
			result.CurrentVersion = migration.Version
			continue
		}
		if err := runner.apply(ctx, conn, migration); err != nil {
			return Result{}, err
		}
		result.Applied = append(result.Applied, migration.Version)
		result.CurrentVersion = migration.Version
	}
	return result, nil
}

// ValidateCurrent verifies the immutable migration ledger without modifying
// database state. Runtime startup uses this path so schema changes are an
// explicit deployment step rather than a side effect of starting every pod.
func (runner *Runner) ValidateCurrent(ctx context.Context, migrations []Migration) (Result, error) {
	if err := Validate(migrations); err != nil {
		return Result{}, err
	}
	if len(migrations) == 0 {
		return Result{}, errors.New("at least one migration is required for schema validation")
	}
	conn, err := runner.pool.Acquire(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("acquire schema validation connection: %w", err)
	}
	defer conn.Release()

	var ledgerExists bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, LedgerTable).Scan(&ledgerExists); err != nil {
		return Result{}, fmt.Errorf("inspect migration ledger: %w", err)
	}
	if !ledgerExists {
		return Result{}, fmt.Errorf("migration ledger %s is missing; run polaris --migrate before starting the gateway", LedgerTable)
	}
	applied, err := loadApplied(ctx, conn)
	if err != nil {
		return Result{}, err
	}
	if err := validateCurrentApplied(migrations, applied); err != nil {
		return Result{}, err
	}
	return Result{CurrentVersion: migrations[len(migrations)-1].Version}, nil
}

func (runner *Runner) acquireAdvisoryLock(ctx context.Context, conn *pgxpool.Conn) error {
	lockCtx, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		var locked bool
		if err := conn.QueryRow(lockCtx, `SELECT pg_try_advisory_lock($1)`, runner.advisoryLockKey).Scan(&locked); err != nil {
			if errors.Is(lockCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("acquire migration advisory lock within %s: %w", lockTimeout, context.DeadlineExceeded)
			}
			return fmt.Errorf("acquire migration advisory lock: %w", err)
		}
		if locked {
			return nil
		}
		select {
		case <-lockCtx.Done():
			return fmt.Errorf("acquire migration advisory lock within %s: %w", lockTimeout, lockCtx.Err())
		case <-ticker.C:
		}
	}
}

type appliedMigration struct {
	name     string
	checksum []byte
}

func validateApplied(migrations []Migration, applied map[int64]appliedMigration) error {
	known := make(map[int64]Migration, len(migrations))
	for _, migration := range migrations {
		known[migration.Version] = migration
	}
	for version, record := range applied {
		migration, ok := known[version]
		if !ok {
			return fmt.Errorf("database contains unknown migration version %d", version)
		}
		checksum := migration.Checksum()
		if record.name != migration.Name || !bytes.Equal(record.checksum, checksum[:]) {
			return fmt.Errorf("migration %d checksum or name does not match the database ledger", version)
		}
	}

	missingEarlierVersion := false
	for _, migration := range migrations {
		_, ok := applied[migration.Version]
		if !ok {
			missingEarlierVersion = true
			continue
		}
		if missingEarlierVersion {
			return fmt.Errorf("database migration ledger is not a contiguous prefix at version %d", migration.Version)
		}
	}
	return nil
}

func validateCurrentApplied(migrations []Migration, applied map[int64]appliedMigration) error {
	if err := validateApplied(migrations, applied); err != nil {
		return err
	}
	if len(applied) != len(migrations) {
		current := int64(0)
		for _, migration := range migrations {
			if _, ok := applied[migration.Version]; !ok {
				return fmt.Errorf("database schema is at version %d; migration %d (%s) is pending; run polaris --migrate", current, migration.Version, migration.Name)
			}
			current = migration.Version
		}
	}
	return nil
}

func loadApplied(ctx context.Context, conn *pgxpool.Conn) (map[int64]appliedMigration, error) {
	rows, err := conn.Query(ctx, `
		SELECT version, name, checksum
		FROM polaris_schema_migrations
		ORDER BY version
	`)
	if err != nil {
		return nil, fmt.Errorf("read migration ledger: %w", err)
	}
	defer rows.Close()

	applied := make(map[int64]appliedMigration)
	for rows.Next() {
		var version int64
		var record appliedMigration
		if err := rows.Scan(&version, &record.name, &record.checksum); err != nil {
			return nil, fmt.Errorf("scan migration ledger: %w", err)
		}
		applied[version] = record
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate migration ledger: %w", err)
	}
	return applied, nil
}

func (runner *Runner) apply(ctx context.Context, conn *pgxpool.Conn, migration Migration) error {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin migration %d: %w", migration.Version, err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if _, err := tx.Exec(ctx, `SELECT set_config('lock_timeout', $1, true)`, lockTimeout.String()); err != nil {
		return fmt.Errorf("set migration %d lock timeout: %w", migration.Version, err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`, statementTimeout.String()); err != nil {
		return fmt.Errorf("set migration %d statement timeout: %w", migration.Version, err)
	}
	if _, err := tx.Exec(ctx, migration.Up); err != nil {
		return fmt.Errorf("apply migration %d (%s): %w", migration.Version, migration.Name, err)
	}
	checksum := migration.Checksum()
	if _, err := tx.Exec(ctx, `
		INSERT INTO polaris_schema_migrations (version, name, checksum)
		VALUES ($1, $2, $3)
	`, migration.Version, migration.Name, checksum[:]); err != nil {
		return fmt.Errorf("record migration %d: %w", migration.Version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit migration %d: %w", migration.Version, err)
	}
	return nil
}

func releaseAdvisoryLock(conn *pgxpool.Conn, key int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var unlocked bool
	if err := conn.QueryRow(ctx, `SELECT pg_advisory_unlock($1)`, key).Scan(&unlocked); err == nil && unlocked {
		conn.Release()
		return
	}
	raw := conn.Hijack()
	_ = raw.Close(ctx)
}
