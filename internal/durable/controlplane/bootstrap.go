package controlplane

import (
	"context"
	"encoding/json"
	"fmt"

	durableaudit "github.com/JiaCheng2004/Polaris/internal/durable/audit"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/jackc/pgx/v5"
)

type BootstrapCommand struct {
	Organization Organization
	Project      Project
	Principal    PrincipalRecord
	Membership   Membership
	Credential   identity.APIKeyCredential
}

type bootstrapGrants struct {
	roles             []string
	actions           []string
	credentialRoles   []string
	credentialActions []string
}

// ValidateBootstrapCommand checks everything that does not need the database,
// so that the command line can refuse a request before it writes the
// credential file.
func ValidateBootstrapCommand(command BootstrapCommand) error {
	_, err := command.validate()
	return err
}

func (command BootstrapCommand) validate() (bootstrapGrants, error) {
	organization, project, principal := command.Organization, command.Project, command.Principal
	membership, credential := command.Membership, command.Credential
	for _, err := range []error{organization.validateNew(), project.validateNew(), principal.validateNew(), membership.validate()} {
		if err != nil {
			return bootstrapGrants{}, err
		}
	}
	if organization.ID != project.OrganizationID || organization.ID != principal.OrganizationID ||
		organization.ID != membership.OrganizationID || project.ID != membership.ProjectID ||
		principal.ID != membership.PrincipalID || project.ID != credential.ProjectID ||
		principal.ID != credential.PrincipalID || credential.ID == "" || !ValidName(credential.Name) ||
		credential.KeyPrefix == "" || credential.SecretHash == "" {
		return bootstrapGrants{}, fmt.Errorf("%w: bootstrap resource identities differ", ErrInvalidGrant)
	}
	var grants bootstrapGrants
	var err error
	if grants.roles, err = normalizeRoles(membership.Roles); err != nil {
		return bootstrapGrants{}, err
	}
	if grants.actions, err = normalizeActions(membership.Actions); err != nil {
		return bootstrapGrants{}, err
	}
	if grants.credentialRoles, err = normalizeRoles(credential.Roles); err != nil {
		return bootstrapGrants{}, err
	}
	if grants.credentialActions, err = normalizeActions(credential.Actions); err != nil {
		return bootstrapGrants{}, err
	}
	if len(grants.credentialRoles) == 0 {
		grants.credentialRoles = grants.roles
	}
	if len(grants.credentialActions) == 0 {
		grants.credentialActions = grants.actions
	}
	if !stringsSubset(grants.credentialRoles, grants.roles) || !stringsSubset(grants.credentialActions, grants.actions) {
		return bootstrapGrants{}, fmt.Errorf("%w: bootstrap credential exceeds membership", ErrInvalidGrant)
	}
	return grants, nil
}

// BootstrapProject creates a project, with an administrator and its API key, in one
// transaction. It uses an organization and a project that exist already, so it can also
// add an administrator to a project whose last key is lost. Repeating a command changes
// nothing, and a command that contradicts what is stored fails with ErrConflict. The
// caller keeps the key, because only a hash of it is stored.
func (repository *Repository) BootstrapProject(ctx context.Context, command BootstrapCommand) error {
	grants, err := command.validate()
	if err != nil {
		return err
	}
	tx, err := repository.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin project bootstrap: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	isNew := false // tells about the latest resource, at the end about the API key
	for _, resource := range bootstrapResources(command, grants) {
		tag, err := tx.Exec(ctx, resource.insert+" ON CONFLICT DO NOTHING", resource.values...)
		if err != nil {
			return writeError("create the "+resource.name, err)
		}
		isNew = tag.RowsAffected() > 0
		var same bool
		if err := tx.QueryRow(ctx, "SELECT "+resource.same, resource.values...).Scan(&same); err != nil {
			return fmt.Errorf("read the %s: %w", resource.name, err)
		}
		if !same {
			return fmt.Errorf("the %s exists already with another name or other rights, or is not active any more: %w", resource.name, ErrConflict)
		}
	}
	if isNew {
		if err := auditBootstrap(ctx, tx, command, grants); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit project bootstrap: %w", err)
	}
	return nil
}

// bootstrapResource is one row of a bootstrap, or the rows of its actions.
type bootstrapResource struct {
	name   string
	insert string
	same   string // whether the stored row is the wanted one
	values []any  // of both statements
}

func bootstrapResources(command BootstrapCommand, grants bootstrapGrants) []bootstrapResource {
	organization, project, principal := command.Organization, command.Project, command.Principal
	membership, credential := command.Membership, command.Credential
	return []bootstrapResource{
		{
			name:   fmt.Sprintf("organization %q", organization.Slug),
			insert: `INSERT INTO organizations (id, slug, name) VALUES ($1::uuid, $2, $3)`,
			same: `EXISTS (
				SELECT 1 FROM organizations WHERE id = $1::uuid AND slug = $2 AND name = $3 AND state = 'active'
			)`,
			values: []any{organization.ID, organization.Slug, organization.Name},
		},
		{
			name:   fmt.Sprintf("project %q", project.Slug),
			insert: `INSERT INTO projects (id, organization_id, slug, name) VALUES ($1::uuid, $2::uuid, $3, $4)`,
			same: `EXISTS (
				SELECT 1 FROM projects
				WHERE id = $1::uuid AND organization_id = $2::uuid AND slug = $3 AND name = $4 AND state = 'active'
			)`,
			values: []any{project.ID, project.OrganizationID, project.Slug, project.Name},
		},
		{
			name:   "administrator",
			insert: `INSERT INTO principals (id, organization_id, kind, display_name) VALUES ($1::uuid, $2::uuid, $3, $4)`,
			same: `EXISTS (
				SELECT 1 FROM principals
				WHERE id = $1::uuid AND organization_id = $2::uuid AND kind = $3 AND display_name = $4 AND state = 'active'
			)`,
			values: []any{principal.ID, principal.OrganizationID, principal.Kind, principal.DisplayName},
		},
		{
			name: "membership of the administrator",
			insert: `INSERT INTO project_memberships (organization_id, project_id, principal_id, roles)
				VALUES ($1::uuid, $2::uuid, $3::uuid, $4::text[])`,
			same: `EXISTS (
				SELECT 1 FROM project_memberships
				WHERE organization_id = $1::uuid AND project_id = $2::uuid AND principal_id = $3::uuid
				  AND roles = $4::text[] AND state = 'active'
			)`,
			values: []any{membership.OrganizationID, membership.ProjectID, membership.PrincipalID, grants.roles},
		},
		{
			name: "list of actions of the administrator",
			insert: `INSERT INTO project_membership_actions (organization_id, project_id, principal_id, action)
				SELECT $1::uuid, $2::uuid, $3::uuid, unnest($4::text[])`,
			same: `$4::text[] = ARRAY(
				SELECT action FROM project_membership_actions
				WHERE organization_id = $1::uuid AND project_id = $2::uuid AND principal_id = $3::uuid AND revoked_at IS NULL
				ORDER BY action COLLATE "C"
			)`,
			values: []any{membership.OrganizationID, membership.ProjectID, membership.PrincipalID, grants.actions},
		},
		{
			name: "API key of the administrator",
			insert: `INSERT INTO api_key_credentials (
					id, organization_id, project_id, principal_id, name, key_prefix, secret_hash, roles, actions, expires_at
				) VALUES ($1, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7, $8::text[], $9::text[], $10::timestamptz)`,
			same: `EXISTS (
				SELECT 1 FROM api_key_credentials
				WHERE id = $1 AND organization_id = $2::uuid AND project_id = $3::uuid AND principal_id = $4::uuid
				  AND name = $5 AND key_prefix = $6 AND secret_hash = $7 AND roles = $8::text[] AND actions = $9::text[]
				  AND expires_at IS NOT DISTINCT FROM $10::timestamptz AND revoked_at IS NULL
			)`,
			values: []any{
				credential.ID, organization.ID, credential.ProjectID, credential.PrincipalID, credential.Name,
				credential.KeyPrefix, credential.SecretHash, grants.credentialRoles, grants.credentialActions, credential.ExpiresAt,
			},
		},
	}
}

// auditBootstrap records the new administrator and its key like those that come from a
// request, so that other administrators of the project notice them.
func auditBootstrap(ctx context.Context, tx pgx.Tx, command BootstrapCommand, grants bootstrapGrants) error {
	principal, credential := command.Principal, command.Credential
	for _, created := range []struct {
		resource, id string
		metadata     map[string]any
	}{
		{"service_account", principal.ID, map[string]any{
			"source": "command_line", "display_name": principal.DisplayName, "roles": grants.roles, "actions": grants.actions,
		}},
		{"api_key", credential.ID, map[string]any{
			"source": "command_line", "name": credential.Name, "principal_id": principal.ID, "key_prefix": credential.KeyPrefix,
			"roles": grants.credentialRoles, "actions": grants.credentialActions, "expires_at": credential.ExpiresAt,
		}},
	} {
		metadata, err := json.Marshal(created.metadata)
		if err != nil {
			return err
		}
		if err := durableaudit.Insert(ctx, tx, durableaudit.Event{
			OrganizationID: command.Organization.ID, ProjectID: command.Project.ID,
			Kind: created.resource + ".created", ResourceType: created.resource, ResourceID: created.id, Metadata: metadata,
		}); err != nil {
			return err
		}
	}
	return nil
}
