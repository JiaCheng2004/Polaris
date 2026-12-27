package integration

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	durableaudit "github.com/JiaCheng2004/Polaris/internal/durable/audit"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/durable/migrate"
	durableschema "github.com/JiaCheng2004/Polaris/internal/durable/schema"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/servicetest"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// isolatedPostgresPool opens a pool on a schema of the test's own.
func isolatedPostgresPool(t *testing.T, configure ...func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(servicetest.Database(t))
	if err != nil {
		t.Fatalf("parse PostgreSQL pool config: %v", err)
	}
	config.MaxConns = 12
	for _, apply := range configure {
		apply(config)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open isolated PostgreSQL pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// productionPool is an isolated pool with the current production schema.
func productionPool(t *testing.T, configure ...func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	pool := isolatedPostgresPool(t, configure...)
	runner := migrate.New(pool, time.Now().UnixNano())
	if _, err := runner.Run(context.Background(), durableschema.Migrations()); err != nil {
		t.Fatalf("run durable migrations: %v", err)
	}
	return pool
}

// inTimeZone sets the time zone of every database session of the pool.
func inTimeZone(name string) func(*pgxpool.Config) {
	return func(config *pgxpool.Config) { config.ConnConfig.RuntimeParams["timezone"] = name }
}

func withConnections(count int32) func(*pgxpool.Config) {
	return func(config *pgxpool.Config) { config.MaxConns = count }
}

type statementCounter struct{ count atomic.Int64 }

func (counter *statementCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	counter.count.Add(1)
	return ctx
}

func (*statementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (counter *statementCounter) attach(config *pgxpool.Config) { config.ConnConfig.Tracer = counter }

func execute(t *testing.T, pool *pgxpool.Pool, statement string, arguments ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), statement, arguments...); err != nil {
		t.Fatalf("execute %q: %v", statement, err)
	}
}

func queryValue[T any](t *testing.T, pool *pgxpool.Pool, query string, arguments ...any) T {
	t.Helper()
	var value T
	if err := pool.QueryRow(context.Background(), query, arguments...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

// bystanders remembers the rows of a table that match a condition. The returned function checks
// that they are still the same. An operation for one record must not touch the others.
func bystanders(t *testing.T, pool *pgxpool.Pool, table, condition string, arguments ...any) (unchanged func(operation string)) {
	t.Helper()
	read := func() string {
		t.Helper()
		return queryValue[string](t, pool, `
			SELECT COALESCE(string_agg(to_jsonb(r)::text, E'\n' ORDER BY to_jsonb(r)::text), '') FROM `+table+` AS r WHERE `+condition, arguments...)
	}
	before := read()
	if before == "" {
		t.Fatalf("%s has no rows that could be touched by mistake", table)
	}
	return func(operation string) {
		t.Helper()
		if after := read(); after != before {
			t.Errorf("%s has changed others in %s:\n%s\nbefore:\n%s", operation, table, after, before)
		}
	}
}

// collide starts operations that need the same row, "TABLE WHERE CONDITION", and lets none of
// them have it before all are waiting. It returns their results. The pool needs two connections
// more.
func collide(t *testing.T, pool *pgxpool.Pool, row string, operations ...func() error) []error {
	t.Helper()
	ctx := context.Background()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	// This lock lets inserts pass that only refer to the row.
	if tag, err := holder.Exec(ctx, `SELECT FROM `+row+` FOR NO KEY UPDATE`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lock %s: %v, %v", row, tag, err)
	}
	results := make([]error, len(operations))
	var running sync.WaitGroup
	for index, operation := range operations {
		running.Go(func() { results[index] = operation() })
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		waiting := queryValue[int](t, pool, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`)
		if waiting == len(operations) {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("only %d of %d operations wait for the row", waiting, len(operations))
			break
		}
	}
	_ = holder.Rollback(ctx)
	running.Wait()
	return results
}

type tenant struct {
	organizationID string
	projectID      string
	otherProjectID string
}

func seedTenant(t *testing.T, pool *pgxpool.Pool) tenant {
	t.Helper()
	seeded := tenant{organizationID: uuid.New().String(), projectID: uuid.New().String(), otherProjectID: uuid.New().String()}
	execute(t, pool, `INSERT INTO organizations (id, slug, name) VALUES ($1::uuid, $2, 'Organization')`,
		seeded.organizationID, seeded.organizationID)
	for _, projectID := range []string{seeded.projectID, seeded.otherProjectID} {
		execute(t, pool, `
			INSERT INTO projects (id, organization_id, slug, name) VALUES ($1::uuid, $2::uuid, $3, 'Project')
		`, projectID, seeded.organizationID, projectID)
	}
	return seeded
}

// seedServiceAccount creates a service account that is an active member of the
// first project.
func seedServiceAccount(t *testing.T, pool *pgxpool.Pool, owner tenant, actions ...identity.Action) string {
	t.Helper()
	principalID := seedPrincipal(t, pool, owner, identity.PrincipalServiceAccount)
	seedMembership(t, pool, owner, principalID, actions...)
	return principalID
}

func seedPrincipal(t *testing.T, pool *pgxpool.Pool, owner tenant, kind identity.PrincipalKind) string {
	t.Helper()
	principalID := uuid.New().String()
	execute(t, pool, `
		INSERT INTO principals (id, organization_id, kind, display_name) VALUES ($1::uuid, $2::uuid, $3, 'Principal')
	`, principalID, owner.organizationID, kind)
	return principalID
}

func seedMembership(t *testing.T, pool *pgxpool.Pool, owner tenant, principalID string, actions ...identity.Action) {
	t.Helper()
	execute(t, pool, `
		INSERT INTO project_memberships (organization_id, project_id, principal_id, roles)
		VALUES ($1::uuid, $2::uuid, $3::uuid, '{developer}')
	`, owner.organizationID, owner.projectID, principalID)
	for _, action := range actions {
		execute(t, pool, `
			INSERT INTO project_membership_actions (organization_id, project_id, principal_id, action)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4)
		`, owner.organizationID, owner.projectID, principalID, action)
	}
}

// account is a service account that may do one thing, with an API key.
type account struct {
	tenant
	principalID  string
	credentialID string
	action       identity.Action
}

func seedAccount(t *testing.T, pool *pgxpool.Pool, owner tenant, action identity.Action) account {
	t.Helper()
	principalID := seedServiceAccount(t, pool, owner, action)
	return account{owner, principalID, seedCredential(t, pool, owner, principalID, action), action}
}

// seedNeighbours creates everybody who could be mistaken for the account: itself in another
// project, a colleague, and an account of another organization.
func seedNeighbours(t *testing.T, pool *pgxpool.Pool, own account) []account {
	t.Helper()
	elsewhere := own
	elsewhere.projectID, elsewhere.otherProjectID = own.otherProjectID, own.projectID
	seedMembership(t, pool, elsewhere.tenant, own.principalID, own.action)
	elsewhere.credentialID = seedCredential(t, pool, elsewhere.tenant, own.principalID, own.action)
	return []account{
		elsewhere, seedAccount(t, pool, own.tenant, own.action), seedAccount(t, pool, seedTenant(t, pool), own.action),
	}
}

// withdrawal is a way in which an account loses its access, and the way back.
type withdrawal struct{ name, end, renew string }

// elsewhere returns the withdrawals that concern neighbours of the account only.
func (a account) elsewhere(neighbours []account) []withdrawal {
	var others []withdrawal
	for _, neighbour := range neighbours {
		others = append(others, neighbour.withdrawals()...)
	}
	own := a.withdrawals()
	return slices.DeleteFunc(others, func(other withdrawal) bool { return slices.Contains(own, other) })
}

func (a account) withdrawals() []withdrawal {
	membership := "project_id = '" + a.projectID + "' AND principal_id = '" + a.principalID + "'"
	change := func(name, table, row, end, renew string) withdrawal {
		return withdrawal{name, "UPDATE " + table + " SET " + end + " WHERE " + row, "UPDATE " + table + " SET " + renew + " WHERE " + row}
	}
	return []withdrawal{
		change("archived organization", "organizations", "id = '"+a.organizationID+"'",
			"state = 'archived', archived_at = clock_timestamp()", "state = 'active', archived_at = NULL"),
		change("archived project", "projects", "id = '"+a.projectID+"'",
			"state = 'archived', archived_at = clock_timestamp()", "state = 'active', archived_at = NULL"),
		change("disabled account", "principals", "id = '"+a.principalID+"'",
			"state = 'disabled', disabled_at = clock_timestamp()", "state = 'active', disabled_at = NULL"),
		change("revoked membership", "project_memberships", membership,
			"state = 'revoked', revoked_at = clock_timestamp()", "state = 'active', revoked_at = NULL"),
		change("revoked action", "project_membership_actions", membership,
			"revoked_at = clock_timestamp()", "revoked_at = NULL"),
		change("membership without the action", "project_membership_actions", membership,
			"action = 'project:read'", "action = '"+string(a.action)+"'"),
		change("key without the action", "api_key_credentials", "id = '"+a.credentialID+"'",
			"actions = '{project:read}'", "actions = '{"+string(a.action)+"}'"),
		change("revoked key", "api_key_credentials", "id = '"+a.credentialID+"'",
			"revoked_at = clock_timestamp()", "revoked_at = NULL"),
		change("expired key", "api_key_credentials", "id = '"+a.credentialID+"'",
			"created_at = created_at - interval '2 days', expires_at = clock_timestamp() - interval '1 day'", "expires_at = NULL"),
	}
}

// seedCredential stores an API key record. Its hash matches no secret.
func seedCredential(t *testing.T, pool *pgxpool.Pool, owner tenant, principalID string, actions ...identity.Action) string {
	t.Helper()
	credentialID := strings.ToLower(rand.Text()[:16])
	execute(t, pool, `
		INSERT INTO api_key_credentials (id, organization_id, project_id, principal_id, name, key_prefix, secret_hash, actions)
		VALUES ($1, $2::uuid, $3::uuid, $4::uuid, 'key', $1, repeat('0', 64), $5)
	`, credentialID, owner.organizationID, owner.projectID, principalID, actions)
	return credentialID
}

func seedBudget(t *testing.T, pool *pgxpool.Pool, owner tenant, limitNanos int64, window budget.WindowKind) string {
	t.Helper()
	budgetID := uuid.New().String()
	execute(t, pool, `
		INSERT INTO hard_budget_policies (id, organization_id, project_id, name, limit_nanos, window_kind)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'Budget', $4, $5)
	`, budgetID, owner.organizationID, owner.projectID, limitNanos, window)
	return budgetID
}

func (owner tenant) event(kind, resourceType, resourceID string) durableaudit.Event {
	return durableaudit.Event{
		OrganizationID: owner.organizationID, ProjectID: owner.projectID, RequestID: "request", ActorKeyID: "key",
		Kind: kind, ResourceType: resourceType, ResourceID: resourceID, Metadata: json.RawMessage(`{}`),
	}
}

// completion acquires a new idempotency key and returns the response to commit
// together with a control-plane change.
func (owner tenant) completion(ctx context.Context, pool *pgxpool.Pool) (idempotency.Completion, error) {
	keys, err := idempotency.New(pool)
	if err != nil {
		return idempotency.Completion{}, err
	}
	claim, err := keys.Claim(ctx, claimCommand(owner.projectID, uuid.New().String(), "input"))
	return idempotency.Completion{Claim: claim, Result: idempotency.Result{Status: 201, Body: []byte(`{}`)}}, err
}

func claimCommand(projectID, key, input string) idempotency.ClaimCommand {
	return idempotency.ClaimCommand{
		RecordID: uuid.New().String(), ProjectID: projectID, Operation: "/v1/test", Key: key,
		InputHash: idempotency.HashInput([]byte(input)), LeaseDuration: time.Minute, Retention: time.Hour,
	}
}
