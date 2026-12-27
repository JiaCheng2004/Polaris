package budget

import (
	"context"
	"errors"
	"fmt"
	"time"

	durableaudit "github.com/JiaCheng2004/Polaris/internal/durable/audit"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/jackc/pgx/v5"
)

const policyColumns = `
	policy.id::text, policy.organization_id::text, policy.project_id::text, policy.name,
	policy.limit_nanos, policy.window_kind, policy.version, policy.created_at, policy.archived_at`

func (policy *Policy) destinations() []any {
	return []any{
		&policy.ID, &policy.OrganizationID, &policy.ProjectID, &policy.Name,
		&policy.LimitNanos, &policy.WindowKind, &policy.Version, &policy.CreatedAt, &policy.ArchivedAt,
	}
}

// CreatePolicyIdempotent stores a policy, its audit event, and the idempotent
// response of the request that created it in one transaction.
func (repository *Repository) CreatePolicyIdempotent(
	ctx context.Context,
	policy Policy,
	event durableaudit.Event,
	completion durableidempotency.Completion,
) error {
	if err := policy.validate(); err != nil {
		return fmt.Errorf("validate hard budget policy: %w", err)
	}
	if policy.CreatedAt.IsZero() {
		policy.CreatedAt = time.Now()
	}
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin hard budget policy create: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockProjectForQuota(ctx, tx, policy.OrganizationID, policy.ProjectID); err != nil {
		return err
	}
	var activeCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM hard_budget_policies
		WHERE project_id = $1::uuid AND state = 'active'
	`, policy.ProjectID).Scan(&activeCount); err != nil {
		return fmt.Errorf("count active hard budget policies: %w", err)
	}
	if activeCount >= MaxActivePoliciesPerProject {
		return ErrQuotaExceeded
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO hard_budget_policies (
			id, organization_id, project_id, name, limit_nanos, window_kind, created_at
		) VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7)
	`, policy.ID, policy.OrganizationID, policy.ProjectID, policy.Name, policy.LimitNanos, policy.WindowKind, policy.CreatedAt.UTC()); err != nil {
		return writeError("create hard budget policy", err)
	}
	if err := durableaudit.Insert(ctx, tx, event); err != nil {
		return err
	}
	if err := durableidempotency.CompleteTx(ctx, tx, completion); err != nil {
		return fmt.Errorf("complete hard budget idempotency: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit hard budget policy create: %w", err)
	}
	return nil
}

// lockProjectForQuota serializes the creation of policies in one project. The
// lock must stay compatible with the key-share lock that every insert with a
// foreign key to the project takes, or steady traffic would block it.
func lockProjectForQuota(ctx context.Context, tx pgx.Tx, organizationID, projectID string) error {
	var active bool
	err := tx.QueryRow(ctx, `
		SELECT project.state = 'active' AND organization.state = 'active'
		FROM projects AS project
		JOIN organizations AS organization ON organization.id = project.organization_id
		WHERE project.organization_id = $1::uuid AND project.id = $2::uuid
		FOR NO KEY UPDATE OF project
	`, organizationID, projectID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock project for hard budget quota: %w", err)
	}
	return nil
}

// HasActivePolicy reports whether spending in the project is limited at all.
func (repository *Repository) HasActivePolicy(ctx context.Context, organizationID, projectID string) (bool, error) {
	var exists bool
	if err := repository.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM hard_budget_policies
			WHERE organization_id = $1::uuid AND project_id = $2::uuid AND state = 'active'
		)
	`, organizationID, projectID).Scan(&exists); err != nil {
		return false, fmt.Errorf("look up hard budget policies: %w", err)
	}
	return exists, nil
}

// ListPolicyUsage returns each active policy with the counters of the window
// that contains at. A policy without a reservation yet reports an empty window.
func (repository *Repository) ListPolicyUsage(ctx context.Context, organizationID, projectID string, at time.Time) ([]PolicyUsage, error) {
	if at.IsZero() {
		at = time.Now()
	}
	rows, err := repository.pool.Query(ctx, `
		SELECT `+policyColumns+`,
		       bounds.window_start, bounds.window_end,
		       COALESCE(usage_window.spent_nanos, 0), COALESCE(usage_window.reserved_nanos, 0)
		FROM hard_budget_policies AS policy
		CROSS JOIN (SELECT $3::timestamptz AT TIME ZONE 'UTC' AS utc) AS moment`+windowBounds+`
		WHERE policy.organization_id = $1::uuid
		  AND policy.project_id = $2::uuid
		  AND policy.state = 'active'
		ORDER BY policy.created_at, policy.id
	`, organizationID, projectID, at.UTC())
	if err != nil {
		return nil, fmt.Errorf("list hard budget policy usage: %w", err)
	}
	usage, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PolicyUsage, error) {
		var item PolicyUsage
		err := row.Scan(append(item.Policy.destinations(), &item.WindowStart, &item.WindowEnd, &item.SpentNanos, &item.ReservedNanos)...)
		// The limit may have been lowered below what is already spent.
		item.RemainingNanos = max(0, item.Policy.LimitNanos-item.SpentNanos-item.ReservedNanos)
		return item, err
	})
	if err != nil {
		return nil, fmt.Errorf("read hard budget policy usage: %w", err)
	}
	return usage, nil
}

// UpdatePolicyAudited changes the name and the limit of an active policy. The
// policy keeps its id and therefore its windows, so everything spent so far
// counts against the new limit. A limit below the current spend is valid: it
// refuses new reservations until the window ends. The window kind cannot be
// changed, because the spend of one kind of window says nothing about another.
func (repository *Repository) UpdatePolicyAudited(
	ctx context.Context,
	policy Policy,
	expectedVersion int64,
	event durableaudit.Event,
) (Policy, error) {
	if err := policy.validate(); err != nil {
		return Policy{}, fmt.Errorf("validate hard budget policy: %w", err)
	}
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Policy{}, fmt.Errorf("begin hard budget policy update: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	current, err := lockPolicy(ctx, tx, policy.OrganizationID, policy.ProjectID, policy.ID, expectedVersion)
	if err != nil {
		return Policy{}, err
	}
	if current.WindowKind != policy.WindowKind {
		return Policy{}, ErrWindowChange
	}
	var updated Policy
	if err := tx.QueryRow(ctx, `
		UPDATE hard_budget_policies AS policy
		SET name = $2, limit_nanos = $3, version = version + 1
		WHERE id = $1::uuid
		RETURNING `+policyColumns,
		policy.ID, policy.Name, policy.LimitNanos).Scan(updated.destinations()...); err != nil {
		return Policy{}, fmt.Errorf("update hard budget policy: %w", err)
	}
	if err := durableaudit.Insert(ctx, tx, event); err != nil {
		return Policy{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Policy{}, fmt.Errorf("commit hard budget policy update: %w", err)
	}
	return updated, nil
}

// ArchivePolicyAudited stops a policy from governing new reservations. Existing
// reservations still settle against its windows.
func (repository *Repository) ArchivePolicyAudited(
	ctx context.Context,
	organizationID string,
	projectID string,
	policyID string,
	expectedVersion int64,
	event durableaudit.Event,
) error {
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin hard budget archive: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := lockPolicy(ctx, tx, organizationID, projectID, policyID, expectedVersion); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE hard_budget_policies
		SET state = 'archived', archived_at = clock_timestamp(), version = version + 1
		WHERE id = $1::uuid
	`, policyID); err != nil {
		return fmt.Errorf("archive hard budget policy: %w", err)
	}
	if err := durableaudit.Insert(ctx, tx, event); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit hard budget archive: %w", err)
	}
	return nil
}

func lockPolicy(ctx context.Context, tx pgx.Tx, organizationID, projectID, policyID string, expectedVersion int64) (Policy, error) {
	var policy Policy
	err := tx.QueryRow(ctx, `
		SELECT `+policyColumns+`
		FROM hard_budget_policies AS policy
		WHERE id = $1::uuid AND organization_id = $2::uuid AND project_id = $3::uuid AND state = 'active'
		FOR NO KEY UPDATE
	`, policyID, organizationID, projectID).Scan(policy.destinations()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Policy{}, ErrNotFound
	}
	if err != nil {
		return Policy{}, fmt.Errorf("lock hard budget policy: %w", err)
	}
	if policy.Version != expectedVersion {
		return Policy{}, ErrConflict
	}
	return policy, nil
}
