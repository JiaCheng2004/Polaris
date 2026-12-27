package controlplane

import (
	"context"
	"errors"
	"fmt"
	"time"

	durableaudit "github.com/JiaCheng2004/Polaris/internal/durable/audit"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/jackc/pgx/v5"
)

var _ identity.APIKeyStore = (*Repository)(nil)

// CreateAPIKeyIdempotent stores a key of a service account together with its
// audit event and the idempotent response. A key without roles or actions gets
// those of the membership; it can never exceed them.
func (repository *Repository) CreateAPIKeyIdempotent(
	ctx context.Context,
	credential identity.APIKeyCredential,
	event durableaudit.Event,
	completion durableidempotency.Completion,
) error {
	if credential.ID == "" || !ValidName(credential.Name) || credential.OrganizationID == "" || credential.ProjectID == "" ||
		credential.PrincipalID == "" || credential.KeyPrefix == "" || credential.SecretHash == "" {
		return errors.New("credential id, name, organization, project, principal, prefix, and secret hash are required")
	}
	if credential.RevokedAt != nil {
		return errors.New("new credentials cannot already be revoked")
	}
	roles, err := normalizeRoles(credential.Roles)
	if err != nil {
		return err
	}
	actions, err := normalizeActions(credential.Actions)
	if err != nil {
		return err
	}
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin API key create: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockProjectForQuota(ctx, tx, credential.OrganizationID, credential.ProjectID); err != nil {
		return err
	}
	var activeCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM api_key_credentials
		WHERE project_id = $1::uuid
		  AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > clock_timestamp())
	`, credential.ProjectID).Scan(&activeCount); err != nil {
		return fmt.Errorf("count active API keys: %w", err)
	}
	if activeCount >= MaxActiveAPIKeysPerProject {
		return ErrQuotaExceeded
	}
	grantedRoles, grantedActions, err := lockServiceAccountGrants(ctx, tx, credential.ProjectID, credential.PrincipalID)
	if err != nil {
		return err
	}
	if len(roles) == 0 {
		roles = grantedRoles
	}
	if len(actions) == 0 {
		actions = grantedActions
	}
	if !stringsSubset(roles, grantedRoles) || !stringsSubset(actions, grantedActions) {
		return fmt.Errorf("%w: credential grants exceed the project membership", ErrInvalidGrant)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO api_key_credentials (
			id, organization_id, project_id, principal_id, name, key_prefix, secret_hash,
			roles, actions, expires_at
		) VALUES ($1, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7, $8::text[], $9::text[], $10)
	`, credential.ID, credential.OrganizationID, credential.ProjectID, credential.PrincipalID,
		credential.Name, credential.KeyPrefix, credential.SecretHash, roles, actions, credential.ExpiresAt); err != nil {
		return writeError("create API key credential", err)
	}
	if err := durableaudit.Insert(ctx, tx, event); err != nil {
		return err
	}
	if err := durableidempotency.CompleteTx(ctx, tx, completion); err != nil {
		return fmt.Errorf("complete API key idempotency: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit API key create: %w", err)
	}
	return nil
}

// lockServiceAccountGrants returns the grants of an active service account and
// keeps them from being revoked until the transaction ends.
func lockServiceAccountGrants(ctx context.Context, tx pgx.Tx, projectID, principalID string) (roles, actions []string, err error) {
	membership, err := loadMembership(ctx, tx, projectID, principalID, lockRow)
	if err != nil {
		return nil, nil, err
	}
	var kind identity.PrincipalKind
	var active bool
	if err := tx.QueryRow(ctx, `
		SELECT kind, state = 'active' FROM principals WHERE id = $1::uuid
	`, principalID).Scan(&kind, &active); err != nil {
		return nil, nil, fmt.Errorf("read API key principal: %w", err)
	}
	if kind != identity.PrincipalServiceAccount {
		return nil, nil, errors.New("API keys may only belong to service-account principals")
	}
	if membership.RevokedAt != nil || !active {
		return nil, nil, ErrInactive
	}
	if roles, err = normalizeRoles(membership.Roles); err != nil {
		return nil, nil, err
	}
	actions, err = normalizeActions(membership.Actions)
	return roles, actions, err
}

func (repository *Repository) LookupAPIKey(ctx context.Context, credentialID string) (identity.APIKeyCredential, error) {
	var credential identity.APIKeyCredential
	var storedRoles, storedActions, membershipRoles, membershipActions []string
	var credentialRevoked, membershipRevoked, principalDisabled, projectArchived, organizationArchived *time.Time
	err := repository.pool.QueryRow(ctx, `
		SELECT credential.id, credential.name, credential.organization_id::text, credential.project_id::text, credential.principal_id::text,
		       credential.key_prefix, credential.secret_hash, credential.roles, credential.actions,
		       credential.expires_at, credential.revoked_at,
		       membership.roles, membership.revoked_at,
		       principal.disabled_at, project.archived_at, organization.archived_at,
		       `+activeActions+`
		FROM api_key_credentials AS credential
		JOIN project_memberships AS membership
		  ON membership.organization_id = credential.organization_id
		 AND membership.project_id = credential.project_id
		 AND membership.principal_id = credential.principal_id
		JOIN principals AS principal ON principal.id = credential.principal_id
		JOIN projects AS project ON project.id = credential.project_id
		JOIN organizations AS organization ON organization.id = credential.organization_id
		WHERE credential.id = $1
	`, credentialID).Scan(
		&credential.ID,
		&credential.Name,
		&credential.OrganizationID,
		&credential.ProjectID,
		&credential.PrincipalID,
		&credential.KeyPrefix,
		&credential.SecretHash,
		&storedRoles,
		&storedActions,
		&credential.ExpiresAt,
		&credentialRevoked,
		&membershipRoles,
		&membershipRevoked,
		&principalDisabled,
		&projectArchived,
		&organizationArchived,
		&membershipActions,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.APIKeyCredential{}, identity.ErrCredentialNotFound
	}
	if err != nil {
		return identity.APIKeyCredential{}, fmt.Errorf("lookup API key credential: %w", err)
	}
	credential.Roles = stringsIntersection(storedRoles, membershipRoles)
	credential.Actions = asActions(stringsIntersection(storedActions, membershipActions))
	credential.RevokedAt = earliest(credentialRevoked, membershipRevoked, principalDisabled, projectArchived, organizationArchived)
	return credential, nil
}

func earliest(times ...*time.Time) *time.Time {
	var result *time.Time
	for _, candidate := range times {
		if candidate == nil {
			continue
		}
		value := candidate.UTC()
		if result == nil || value.Before(*result) {
			result = &value
		}
	}
	return result
}

func (repository *Repository) ListAPIKeysPage(
	ctx context.Context,
	projectID string,
	includeRevoked bool,
	request PageRequest,
) (APIKeyPage, error) {
	request, err := request.normalized()
	if err != nil {
		return APIKeyPage{}, err
	}
	query := `
		SELECT id, name, project_id::text, principal_id::text, key_prefix, roles, actions,
		       created_at, expires_at, revoked_at, last_used_at
		FROM api_key_credentials
		WHERE project_id = $1::uuid`
	if !includeRevoked {
		query += ` AND revoked_at IS NULL`
	}
	args := []any{projectID}
	if request.BeforeCreatedAt != nil {
		args = append(args, *request.BeforeCreatedAt, request.BeforeID)
		query += fmt.Sprintf(` AND (created_at, id) < ($%d, $%d)`, len(args)-1, len(args))
	}
	args = append(args, request.Limit+1)
	query += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args))
	rows, err := repository.pool.Query(ctx, query, args...)
	if err != nil {
		return APIKeyPage{}, fmt.Errorf("list API keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (APIKeyMetadata, error) {
		var key APIKeyMetadata
		var actions []string
		err := row.Scan(
			&key.ID,
			&key.Name,
			&key.ProjectID,
			&key.PrincipalID,
			&key.KeyPrefix,
			&key.Roles,
			&actions,
			&key.CreatedAt,
			&key.ExpiresAt,
			&key.RevokedAt,
			&key.LastUsedAt,
		)
		key.Actions = asActions(actions)
		return key, err
	})
	if err != nil {
		return APIKeyPage{}, fmt.Errorf("read API keys: %w", err)
	}
	if len(keys) <= request.Limit {
		return APIKeyPage{Data: keys}, nil
	}
	keys = keys[:request.Limit]
	last := keys[len(keys)-1]
	return APIKeyPage{Data: keys, HasMore: true, NextCursor: &PageCursor{CreatedAt: last.CreatedAt, ID: last.ID}}, nil
}

// RevokeAPIKeyAudited revokes a key. Revoking it again changes nothing.
func (repository *Repository) RevokeAPIKeyAudited(ctx context.Context, projectID, credentialID string, event durableaudit.Event) error {
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin API key revoke: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	result, err := tx.Exec(ctx, `
		UPDATE api_key_credentials
		SET revoked_at = clock_timestamp(), version = version + 1
		WHERE project_id = $1::uuid AND id = $2 AND revoked_at IS NULL
	`, projectID, credentialID)
	if err != nil {
		return fmt.Errorf("revoke API key credential: %w", err)
	}
	if result.RowsAffected() == 0 {
		var exists bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM api_key_credentials WHERE project_id = $1::uuid AND id = $2)
		`, projectID, credentialID).Scan(&exists); err != nil {
			return fmt.Errorf("find API key credential: %w", err)
		}
		if !exists {
			return ErrNotFound
		}
		return nil
	}
	if err := durableaudit.Insert(ctx, tx, event); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit API key revoke: %w", err)
	}
	return nil
}

// UpdateAPIKeyLastUsed records the use of a key with a resolution of one
// minute. Authentication calls it for every request, so repeated calls within
// that minute do not reach the database.
func (repository *Repository) UpdateAPIKeyLastUsed(ctx context.Context, projectID, credentialID string) error {
	if _, recent := repository.recentlyUsed.Get(credentialID); recent {
		return nil
	}
	repository.recentlyUsed.Set(credentialID, struct{}{})
	if _, err := repository.pool.Exec(ctx, `
		UPDATE api_key_credentials
		SET last_used_at = clock_timestamp()
		WHERE project_id = $1::uuid AND id = $2
		  AND (last_used_at IS NULL OR last_used_at < clock_timestamp() - interval '1 minute')
	`, projectID, credentialID); err != nil {
		repository.recentlyUsed.Delete(credentialID)
		return fmt.Errorf("update API key last used: %w", err)
	}
	return nil
}
