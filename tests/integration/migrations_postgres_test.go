package integration

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/durable/migrate"
	durableschema "github.com/JiaCheng2004/Polaris/internal/durable/schema"
	"github.com/JiaCheng2004/Polaris/internal/identity"
)

func TestMigrationsRunOnceAcrossReplicas(t *testing.T) {
	pool := isolatedPostgresPool(t)
	ctx := context.Background()

	lockKey := migrate.DefaultAdvisoryLockKey + 101
	firstRunner := migrate.New(pool, lockKey)
	secondRunner := migrate.New(pool, lockKey)

	start := make(chan struct{})
	results := make(chan migrate.Result, 2)
	errorsCh := make(chan error, 2)
	var runners sync.WaitGroup
	for _, runner := range []*migrate.Runner{firstRunner, secondRunner} {
		runners.Go(func() {
			<-start
			result, runErr := runner.Run(ctx, durableschema.Migrations())
			results <- result
			errorsCh <- runErr
		})
	}
	close(start)
	runners.Wait()
	close(results)
	close(errorsCh)
	migrations := durableschema.Migrations()
	wantVersion := migrations[len(migrations)-1].Version
	for runErr := range errorsCh {
		if runErr != nil {
			t.Fatalf("concurrent migration error = %v", runErr)
		}
	}
	applied := 0
	for result := range results {
		applied += len(result.Applied)
		if result.CurrentVersion != wantVersion {
			t.Fatalf("current migration version = %d, want %d", result.CurrentVersion, wantVersion)
		}
	}
	if applied != len(migrations) {
		t.Fatalf("concurrent runners applied %d migrations, want %d", applied, len(migrations))
	}

	modified := durableschema.Migrations()
	modified[0].Up += "\nSELECT 1;"
	if _, err := firstRunner.Run(ctx, modified); err == nil {
		t.Fatal("expected migration checksum drift to fail")
	}
}

func TestFileLifecycleMigrationRejectsUnscopedLegacyObjects(t *testing.T) {
	pool := isolatedPostgresPool(t)
	ctx := context.Background()
	migrations := durableschema.Migrations()
	runner := migrate.New(pool, migrate.DefaultAdvisoryLockKey+102)
	result, err := runner.Run(ctx, migrations[:4])
	if err != nil || result.CurrentVersion != 4 {
		t.Fatalf("migrate through v4 = %#v, %v", result, err)
	}
	owner := seedTenant(t, pool)
	execute(t, pool, `
		INSERT INTO files (
			polaris_id, organization_id, project_id, key_id, sha256, size,
			mime_type, original_filename, purpose, blob_key
		) VALUES ('pl_file_legacy_external', $1::uuid, $2::uuid, 'credential', $3, 7, 'text/plain', 'legacy.txt', 'user_data', 'legacy/object')
	`, owner.organizationID, owner.projectID, strings.Repeat("a", 64))
	if _, err := runner.Run(ctx, migrations); err == nil || !strings.Contains(err.Error(), "requires legacy blob objects and provider handles to be drained") {
		t.Fatalf("expected scoped-cleanup migration refusal, got %v", err)
	}
	var version int
	if err := pool.QueryRow(ctx, `SELECT MAX(version) FROM polaris_schema_migrations`).Scan(&version); err != nil || version != 4 {
		t.Fatalf("migration ledger advanced after refusal: version=%d err=%v", version, err)
	}
}

func TestRecoveryMigrationKeepsExistingRows(t *testing.T) {
	pool := isolatedPostgresPool(t)
	ctx := context.Background()
	migrations := durableschema.Migrations()
	runner := migrate.New(pool, migrate.DefaultAdvisoryLockKey+103)
	if _, err := runner.Run(ctx, migrations[:11]); err != nil {
		t.Fatal(err)
	}
	owner := seedTenant(t, pool)
	principalID := seedServiceAccount(t, pool, owner)
	credentialID := seedCredential(t, pool, owner, principalID, identity.ActionRealtimeCreate)
	execute(t, pool, `
		INSERT INTO realtime_session_claims (
			jti, kind, organization_id, project_id, principal_id, credential_id, provider, model,
			budget_reservation_nanos, expires_at
		) VALUES (repeat('0', 48), 'realtime_audio', $1::uuid, $2::uuid, $3::uuid, $4, 'openai', 'model',
		          0, clock_timestamp() + interval '1 hour')
	`, owner.organizationID, owner.projectID, principalID, credentialID)
	reservationID := uuid.New().String()
	execute(t, pool, `
		INSERT INTO hard_budget_reservations (
			id, organization_id, project_id, operation_id, input_hash, state, requested_nanos, expires_at
		) VALUES ($1::uuid, $2::uuid, $3::uuid, 'operation', decode(repeat('00', 32), 'hex'), 'held', 5, clock_timestamp() + interval '1 hour')
	`, reservationID, owner.organizationID, owner.projectID)

	if _, err := runner.Run(ctx, migrations); err != nil {
		t.Fatalf("migrate to the current version: %v", err)
	}
	if revision := queryValue[string](t, pool, `SELECT provider_revision FROM realtime_session_claims`); revision != "unknown" {
		t.Errorf("provider revision of an old session = %q, want unknown", revision)
	}
	budgets, err := budget.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := budgets.Release(ctx, owner.projectID, reservationID); err != nil {
		t.Errorf("Release(old reservation) error = %v", err)
	}
}

func TestDurableMigrationRollback(t *testing.T) {
	pool := isolatedPostgresPool(t)
	ctx := context.Background()
	runner := migrate.New(pool, migrate.DefaultAdvisoryLockKey+202)
	broken := []migrate.Migration{
		{
			Version: 1,
			Name:    "broken",
			Up:      "CREATE TABLE migration_should_rollback (id INTEGER); SELECT 1 / 0;",
		},
	}
	if _, err := runner.Run(ctx, broken); err == nil {
		t.Fatal("expected broken migration to fail")
	}
	var tableName *string
	if err := pool.QueryRow(ctx, `SELECT to_regclass('migration_should_rollback')::text`).Scan(&tableName); err != nil {
		t.Fatalf("query rolled-back table error = %v", err)
	}
	if tableName != nil {
		t.Fatalf("migration table survived rollback: %q", *tableName)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM polaris_schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("query migration ledger error = %v", err)
	}
	if count != 0 {
		t.Fatalf("migration ledger contains %d rows after rollback", count)
	}
}

func TestProductionSchemaPreflightRejectsLegacyProjects(t *testing.T) {
	pool := isolatedPostgresPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		CREATE TABLE projects (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			description TEXT,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
	`); err != nil {
		t.Fatalf("create legacy projects fixture: %v", err)
	}
	if err := durableschema.Preflight(ctx, pool); !errors.Is(err, durableschema.ErrLegacySchema) {
		t.Fatalf("Preflight() error = %v, want ErrLegacySchema", err)
	}
}
