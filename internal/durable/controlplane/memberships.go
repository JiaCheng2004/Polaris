package controlplane

import (
	"context"
	"errors"
	"fmt"

	durableaudit "github.com/JiaCheng2004/Polaris/internal/durable/audit"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (repository *Repository) GetMembership(ctx context.Context, projectID, principalID string) (Membership, error) {
	return loadMembership(ctx, repository.pool, projectID, principalID, "")
}

// RevokeMembershipAudited ends a principal's access to a project and revokes
// the API keys that depend on it. Revoking it again changes nothing.
func (repository *Repository) RevokeMembershipAudited(
	ctx context.Context,
	projectID string,
	principalID string,
	event durableaudit.Event,
) (Membership, error) {
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Membership{}, fmt.Errorf("begin membership revoke: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	membership, err := loadMembership(ctx, tx, projectID, principalID, lockRow)
	if err != nil || membership.RevokedAt != nil {
		return membership, err
	}
	if err := tx.QueryRow(ctx, `
		UPDATE project_memberships
		SET state = 'revoked', revoked_at = clock_timestamp(), version = version + 1
		WHERE project_id = $1::uuid AND principal_id = $2::uuid
		RETURNING version, revoked_at
	`, projectID, principalID).Scan(&membership.Version, &membership.RevokedAt); err != nil {
		return Membership{}, fmt.Errorf("revoke project membership: %w", err)
	}
	membership.Actions = nil
	if _, err := tx.Exec(ctx, `
		UPDATE project_membership_actions
		SET revoked_at = clock_timestamp()
		WHERE project_id = $1::uuid AND principal_id = $2::uuid AND revoked_at IS NULL
	`, projectID, principalID); err != nil {
		return Membership{}, fmt.Errorf("revoke project membership actions: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE api_key_credentials
		SET revoked_at = clock_timestamp(), version = version + 1
		WHERE project_id = $1::uuid AND principal_id = $2::uuid AND revoked_at IS NULL
	`, projectID, principalID); err != nil {
		return Membership{}, fmt.Errorf("revoke project membership API keys: %w", err)
	}
	if err := durableaudit.Insert(ctx, tx, event); err != nil {
		return Membership{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Membership{}, fmt.Errorf("commit membership revoke: %w", err)
	}
	return membership, nil
}

// lockRow excludes other changes to a membership, but not the inserts that
// refer to it.
const lockRow = ` FOR NO KEY UPDATE OF membership`

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func loadMembership(ctx context.Context, database rowQuerier, projectID, principalID, lock string) (Membership, error) {
	var membership Membership
	var actions []string
	err := database.QueryRow(ctx, `
		SELECT membership.organization_id::text, membership.project_id::text, membership.principal_id::text,
		       membership.roles, membership.version, membership.created_at, membership.revoked_at,
		       `+activeActions+`
		FROM project_memberships AS membership
		WHERE membership.project_id = $1::uuid AND membership.principal_id = $2::uuid`+lock,
		projectID, principalID).Scan(
		&membership.OrganizationID,
		&membership.ProjectID,
		&membership.PrincipalID,
		&membership.Roles,
		&membership.Version,
		&membership.CreatedAt,
		&membership.RevokedAt,
		&actions,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Membership{}, ErrNotFound
	}
	if err != nil {
		return Membership{}, fmt.Errorf("get project membership: %w", err)
	}
	membership.Actions = asActions(actions)
	return membership, nil
}

// activeActions selects the actions that "membership" currently grants.
const activeActions = `ARRAY(
	SELECT action.action
	FROM project_membership_actions AS action
	WHERE action.project_id = membership.project_id
	  AND action.principal_id = membership.principal_id
	  AND action.revoked_at IS NULL
	ORDER BY action.action
)`

func asActions(values []string) []identity.Action {
	actions := make([]identity.Action, len(values))
	for index, value := range values {
		actions[index] = identity.Action(value)
	}
	return actions
}
