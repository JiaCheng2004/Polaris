package controlplane

import (
	"context"
	"fmt"
	"time"

	durableaudit "github.com/JiaCheng2004/Polaris/internal/durable/audit"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/jackc/pgx/v5"
)

// CreateServiceAccountIdempotent stores a service account and its membership
// together with the audit event and the idempotent response.
func (repository *Repository) CreateServiceAccountIdempotent(
	ctx context.Context,
	account ServiceAccount,
	event durableaudit.Event,
	completion durableidempotency.Completion,
) (ServiceAccount, error) {
	principal, membership := &account.Principal, &account.Membership
	if err := principal.validateNew(); err != nil {
		return ServiceAccount{}, err
	}
	if err := membership.validate(); err != nil {
		return ServiceAccount{}, err
	}
	if membership.OrganizationID != principal.OrganizationID || membership.PrincipalID != principal.ID {
		return ServiceAccount{}, fmt.Errorf("%w: service account and membership identities differ", ErrInvalidGrant)
	}
	if principal.CreatedAt.IsZero() {
		principal.CreatedAt = time.Now()
	}
	if membership.CreatedAt.IsZero() {
		membership.CreatedAt = principal.CreatedAt
	}
	roles, _ := normalizeRoles(membership.Roles)
	actions, _ := normalizeActions(membership.Actions)

	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return ServiceAccount{}, fmt.Errorf("begin service account create: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockProjectForQuota(ctx, tx, principal.OrganizationID, membership.ProjectID); err != nil {
		return ServiceAccount{}, err
	}
	var activeCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM project_memberships AS membership
		JOIN principals AS principal ON principal.id = membership.principal_id
		WHERE membership.project_id = $1::uuid
		  AND membership.state = 'active'
		  AND principal.kind = 'service_account'
		  AND principal.state = 'active'
	`, membership.ProjectID).Scan(&activeCount); err != nil {
		return ServiceAccount{}, fmt.Errorf("count active service accounts: %w", err)
	}
	if activeCount >= MaxActiveServiceAccountsPerProject {
		return ServiceAccount{}, ErrQuotaExceeded
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO principals (id, organization_id, kind, display_name, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5)
	`, principal.ID, principal.OrganizationID, principal.Kind, principal.DisplayName, principal.CreatedAt.UTC()); err != nil {
		return ServiceAccount{}, writeError("create service account principal", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO project_memberships (organization_id, project_id, principal_id, roles, created_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::text[], $5)
	`, membership.OrganizationID, membership.ProjectID, membership.PrincipalID, roles, membership.CreatedAt.UTC()); err != nil {
		return ServiceAccount{}, writeError("create service account membership", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO project_membership_actions (organization_id, project_id, principal_id, action)
		SELECT $1::uuid, $2::uuid, $3::uuid, unnest($4::text[])
	`, membership.OrganizationID, membership.ProjectID, membership.PrincipalID, actions); err != nil {
		return ServiceAccount{}, writeError("create service account actions", err)
	}
	if err := durableaudit.Insert(ctx, tx, event); err != nil {
		return ServiceAccount{}, err
	}
	if err := durableidempotency.CompleteTx(ctx, tx, completion); err != nil {
		return ServiceAccount{}, fmt.Errorf("complete service account idempotency: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return ServiceAccount{}, fmt.Errorf("commit service account create: %w", err)
	}
	principal.Version, membership.Version = 1, 1
	membership.Roles, membership.Actions = roles, asActions(actions)
	return account, nil
}

func (repository *Repository) ListServiceAccountsPage(
	ctx context.Context,
	organizationID string,
	projectID string,
	request PageRequest,
) (ServiceAccountPage, error) {
	request, err := request.normalized()
	if err != nil {
		return ServiceAccountPage{}, err
	}
	query := `
		SELECT principal.id::text, principal.organization_id::text, principal.kind,
		       principal.display_name, principal.version, principal.created_at, principal.disabled_at,
		       membership.project_id::text, membership.roles, membership.version,
		       membership.created_at, membership.revoked_at, ` + activeActions + `
		FROM principals AS principal
		JOIN project_memberships AS membership
		  ON membership.organization_id = principal.organization_id
		 AND membership.principal_id = principal.id
		WHERE principal.organization_id = $1::uuid
		  AND membership.project_id = $2::uuid
		  AND principal.kind = 'service_account'`
	args := []any{organizationID, projectID}
	if request.BeforeCreatedAt != nil {
		query += ` AND (membership.created_at, principal.id) < ($3, $4::uuid)`
		args = append(args, *request.BeforeCreatedAt, request.BeforeID)
	}
	args = append(args, request.Limit+1)
	query += fmt.Sprintf(` ORDER BY membership.created_at DESC, principal.id DESC LIMIT $%d`, len(args))
	rows, err := repository.pool.Query(ctx, query, args...)
	if err != nil {
		return ServiceAccountPage{}, fmt.Errorf("list service accounts: %w", err)
	}
	accounts, err := pgx.CollectRows(rows, scanServiceAccount)
	if err != nil {
		return ServiceAccountPage{}, fmt.Errorf("read service accounts: %w", err)
	}
	if len(accounts) <= request.Limit {
		return ServiceAccountPage{Data: accounts}, nil
	}
	accounts = accounts[:request.Limit]
	last := accounts[len(accounts)-1]
	return ServiceAccountPage{
		Data: accounts, HasMore: true,
		NextCursor: &PageCursor{CreatedAt: last.Membership.CreatedAt, ID: last.Principal.ID},
	}, nil
}

func scanServiceAccount(row pgx.CollectableRow) (ServiceAccount, error) {
	var account ServiceAccount
	var actions []string
	err := row.Scan(
		&account.Principal.ID,
		&account.Principal.OrganizationID,
		&account.Principal.Kind,
		&account.Principal.DisplayName,
		&account.Principal.Version,
		&account.Principal.CreatedAt,
		&account.Principal.DisabledAt,
		&account.Membership.ProjectID,
		&account.Membership.Roles,
		&account.Membership.Version,
		&account.Membership.CreatedAt,
		&account.Membership.RevokedAt,
		&actions,
	)
	account.Membership.OrganizationID = account.Principal.OrganizationID
	account.Membership.PrincipalID = account.Principal.ID
	account.Membership.Actions = asActions(actions)
	return account, err
}
