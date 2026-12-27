package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/durable/controlplane"
	"github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/jackc/pgx/v5/pgxpool"
)

var testPeppers = identity.PepperSet{
	ActiveID: "integration",
	Values:   map[string][]byte{"integration": bytes.Repeat([]byte{0x4a}, 32)},
}

type controlPlaneFixture struct {
	tenant
	pool         *pgxpool.Pool
	controlPlane *controlplane.Repository
}

func newControlPlaneFixture(t *testing.T, configure ...func(*pgxpool.Config)) *controlPlaneFixture {
	t.Helper()
	pool := productionPool(t, configure...)
	repository, err := controlplane.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	return &controlPlaneFixture{tenant: seedTenant(t, pool), pool: pool, controlPlane: repository}
}

// neighbour is the same for the other project of the organization.
func (fixture *controlPlaneFixture) neighbour() *controlPlaneFixture {
	other := *fixture
	other.projectID, other.otherProjectID = fixture.otherProjectID, fixture.projectID
	return &other
}

func (fixture *controlPlaneFixture) serviceAccount() controlplane.ServiceAccount {
	id := uuid.New().String()
	return controlplane.ServiceAccount{
		Principal: controlplane.PrincipalRecord{
			ID: id, OrganizationID: fixture.organizationID, Kind: identity.PrincipalServiceAccount, DisplayName: "worker",
		},
		Membership: controlplane.Membership{
			OrganizationID: fixture.organizationID, ProjectID: fixture.projectID, PrincipalID: id,
			Roles: []string{"operator", "developer", "operator"}, Actions: []identity.Action{identity.ActionProjectRead},
		},
	}
}

func (fixture *controlPlaneFixture) createServiceAccount(ctx context.Context, account controlplane.ServiceAccount) error {
	completion, err := fixture.completion(ctx, fixture.pool)
	if err != nil {
		return err
	}
	_, err = fixture.controlPlane.CreateServiceAccountIdempotent(ctx, account,
		fixture.event("service_account.created", "service_account", account.Principal.ID), completion)
	return err
}

func (fixture *controlPlaneFixture) createAPIKey(ctx context.Context, principalID string, roles []string, actions ...identity.Action) (identity.GeneratedAPIKey, error) {
	generated, err := identity.GenerateAPIKey(rand.Reader, "test", testPeppers, identity.APIKeyCredential{
		Name: "key", OrganizationID: fixture.organizationID, ProjectID: fixture.projectID, PrincipalID: principalID,
		Roles: roles, Actions: actions,
	})
	if err != nil {
		return identity.GeneratedAPIKey{}, err
	}
	completion, err := fixture.completion(ctx, fixture.pool)
	if err != nil {
		return identity.GeneratedAPIKey{}, err
	}
	return generated, fixture.controlPlane.CreateAPIKeyIdempotent(ctx, generated.Credential,
		fixture.event("api_key.created", "api_key", generated.Credential.ID), completion)
}

func (fixture *controlPlaneFixture) mustCreateAPIKey(t *testing.T, principalID string, actions ...identity.Action) identity.GeneratedAPIKey {
	t.Helper()
	generated, err := fixture.createAPIKey(context.Background(), principalID, nil, actions...)
	if err != nil {
		t.Fatalf("CreateAPIKeyIdempotent() error = %v", err)
	}
	return generated
}

// A resource, its audit event, and the stored response exist together or not
// at all.
func TestControlPlaneCreateIsAtomic(t *testing.T) {
	fixture := newControlPlaneFixture(t)
	ctx := context.Background()
	keys, err := idempotency.New(fixture.pool)
	if err != nil {
		t.Fatal(err)
	}
	command := claimCommand(fixture.projectID, "create", "input")
	claim, err := keys.Claim(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	account := fixture.serviceAccount()
	completion := idempotency.Completion{Claim: claim, Result: idempotency.Result{Status: 201, Body: []byte(`{"id":"account"}`)}}
	event := fixture.event("service_account.created", "service_account", account.Principal.ID)
	stored := func() [3]int {
		return [3]int{
			queryValue[int](t, fixture.pool, `SELECT count(*) FROM project_memberships`),
			queryValue[int](t, fixture.pool, `SELECT count(*) FROM audit_events`),
			queryValue[int](t, fixture.pool, `SELECT count(*) FROM idempotency_records WHERE state = 'completed'`),
		}
	}

	badEvent := event
	badEvent.Metadata = json.RawMessage(`[]`)
	if _, err := fixture.controlPlane.CreateServiceAccountIdempotent(ctx, account, badEvent, completion); err == nil {
		t.Fatal("an invalid audit event did not stop the change")
	}
	lostClaim := completion
	lostClaim.Claim.Record.ClaimToken = "another owner"
	if _, err := fixture.controlPlane.CreateServiceAccountIdempotent(ctx, account, event, lostClaim); !errors.Is(err, idempotency.ErrClaimLost) {
		t.Fatalf("create with a lost claim: %v, want ErrClaimLost", err)
	}
	if got := stored(); got != [3]int{} {
		t.Fatalf("refused creates stored memberships, events, responses = %v", got)
	}

	created, err := fixture.controlPlane.CreateServiceAccountIdempotent(ctx, account, event, completion)
	if err != nil {
		t.Fatalf("CreateServiceAccountIdempotent() error = %v", err)
	}
	if !slices.Equal(created.Membership.Roles, []string{"developer", "operator"}) || created.Principal.Version != 1 || created.Principal.CreatedAt.IsZero() {
		t.Fatalf("created service account = %+v", created)
	}
	if got := stored(); got != [3]int{1, 1, 1} {
		t.Fatalf("stored memberships, events, responses = %v, want one each", got)
	}
	replay, err := keys.Claim(ctx, command)
	if err != nil || replay.Outcome != idempotency.OutcomeReplay || string(replay.Record.Result.Body) != `{"id":"account"}` {
		t.Fatalf("Claim(again) = %+v, %v, want the stored response", replay, err)
	}
}

// bootstrapCommand creates a project with an administrator. It returns the API key, too.
func bootstrapCommand(t *testing.T, owner tenant, actions ...identity.Action) (controlplane.BootstrapCommand, string) {
	t.Helper()
	principalID, roles := uuid.New().String(), []string{"administrator"}
	generated, err := identity.GenerateAPIKey(rand.Reader, "test", testPeppers, identity.APIKeyCredential{
		Name: "bootstrap administrator", OrganizationID: owner.organizationID, ProjectID: owner.projectID, PrincipalID: principalID,
		Roles: roles, Actions: actions,
	})
	if err != nil {
		t.Fatal(err)
	}
	return controlplane.BootstrapCommand{
		Organization: controlplane.Organization{ID: owner.organizationID, Slug: "organization", Name: "Organization"},
		Project:      controlplane.Project{ID: owner.projectID, OrganizationID: owner.organizationID, Slug: "project", Name: "Project"},
		Principal: controlplane.PrincipalRecord{
			ID: principalID, OrganizationID: owner.organizationID, Kind: identity.PrincipalServiceAccount, DisplayName: "Administrator",
		},
		Membership: controlplane.Membership{
			OrganizationID: owner.organizationID, ProjectID: owner.projectID, PrincipalID: principalID, Roles: roles, Actions: actions,
		},
		Credential: generated.Credential,
	}, generated.Plaintext
}

func TestProjectBootstrapCanBeRepeated(t *testing.T) {
	pool := productionPool(t)
	ctx := context.Background()
	repository, err := controlplane.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	command, key := bootstrapCommand(t, tenant{organizationID: uuid.New().String(), projectID: uuid.New().String()}, identity.AllActions()...)
	for range 2 {
		if err := repository.BootstrapProject(ctx, command); err != nil {
			t.Fatalf("BootstrapProject() error = %v", err)
		}
	}
	if count := queryValue[int](t, pool, `SELECT count(*) FROM api_key_credentials`); count != 1 {
		t.Fatalf("credentials = %d, want 1", count)
	}
	if _, err := (identity.APIKeyAuthenticator{Store: repository, Peppers: testPeppers}).Authenticate(ctx, key); err != nil {
		t.Fatalf("the bootstrap key does not work: %v", err)
	}
	renamed := command
	renamed.Project.Name = "Different project"
	fewerActions := command
	fewerActions.Membership.Actions = []identity.Action{identity.ActionInteract}
	fewerActions.Credential.Actions = fewerActions.Membership.Actions
	otherOrganization := command
	otherOrganization.Organization.Name = "Different organization"
	otherKey := command
	otherKey.Credential.SecretHash = "sha256:" + strings.Repeat("0", 64)
	for name, changed := range map[string]controlplane.BootstrapCommand{
		"name": renamed, "actions": fewerActions, "organization": otherOrganization, "key": otherKey,
	} {
		if err := repository.BootstrapProject(ctx, changed); !errors.Is(err, controlplane.ErrConflict) {
			t.Errorf("BootstrapProject(changed %s) error = %v, want ErrConflict", name, err)
		}
	}
}

// Whoever repeats a bootstrap has to learn that the key does not work any more, or that a name
// belongs to somebody else.
func TestProjectBootstrapNoticesWhatHasChanged(t *testing.T) {
	pool := productionPool(t)
	ctx := context.Background()
	repository, err := controlplane.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	home := tenant{organizationID: uuid.New().String(), projectID: uuid.New().String(), otherProjectID: uuid.New().String()}
	colleague, _ := bootstrapCommand(t, home, identity.ActionInteract)
	command, _ := bootstrapCommand(t, home, identity.ActionInteract)
	for _, administrator := range []controlplane.BootstrapCommand{colleague, command} {
		if err := repository.BootstrapProject(ctx, administrator); err != nil {
			t.Fatal(err)
		}
	}
	own := account{home, command.Principal.ID, command.Credential.ID, identity.ActionInteract}
	execute(t, pool, `INSERT INTO projects (id, organization_id, slug, name) VALUES ($1::uuid, $2::uuid, 'other', 'Project')`,
		home.otherProjectID, home.organizationID)
	seedNeighbours(t, pool, own)
	execute(t, pool, `UPDATE project_memberships SET roles = '{administrator}'`)

	change := func(name, table, id, end, renew string) withdrawal {
		return withdrawal{name, "UPDATE " + table + " SET " + end + " WHERE id = '" + id + "'", "UPDATE " + table + " SET " + renew + " WHERE id = '" + id + "'"}
	}
	membership := " WHERE project_id = '" + own.projectID + "' AND principal_id = '" + own.principalID + "'"
	for _, difference := range append(own.withdrawals(),
		change("organization with another slug", "organizations", own.organizationID, "slug = 'changed'", "slug = 'organization'"),
		change("project with another slug", "projects", own.projectID, "slug = 'changed'", "slug = 'project'"),
		change("another kind of account", "principals", own.principalID, "kind = 'user'", "kind = 'service_account'"),
		change("account with another name", "principals", own.principalID, "display_name = 'changed'", "display_name = 'Administrator'"),
		withdrawal{
			"account with other roles", "UPDATE project_memberships SET roles = '{developer}'" + membership,
			"UPDATE project_memberships SET roles = '{administrator}'" + membership,
		},
		change("key with another name", "api_key_credentials", own.credentialID, "name = 'changed'", "name = '"+command.Credential.Name+"'"),
		change("key with other roles", "api_key_credentials", own.credentialID, "roles = '{developer}'", "roles = '{administrator}'"),
		change("key with another prefix", "api_key_credentials", own.credentialID, "key_prefix = 'changed'", "key_prefix = '"+command.Credential.KeyPrefix+"'"),
	) {
		execute(t, pool, difference.end)
		if err := repository.BootstrapProject(ctx, command); !errors.Is(err, controlplane.ErrConflict) {
			t.Errorf("%s: BootstrapProject() error = %v, want ErrConflict", difference.name, err)
		}
		execute(t, pool, difference.renew)
		if err := repository.BootstrapProject(ctx, command); err != nil {
			t.Errorf("%s, renewed: BootstrapProject() error = %v", difference.name, err)
		}
	}

	accounts := queryValue[int](t, pool, `SELECT count(*) FROM principals`)
	for name, owner := range map[string]tenant{
		"organization": {organizationID: uuid.New().String(), projectID: uuid.New().String()},
		"project":      {organizationID: own.organizationID, projectID: uuid.New().String()},
	} {
		namesake, _ := bootstrapCommand(t, owner, identity.ActionInteract)
		if err := repository.BootstrapProject(ctx, namesake); !errors.Is(err, controlplane.ErrConflict) {
			t.Errorf("another %s has the slug: BootstrapProject() error = %v, want ErrConflict", name, err)
		}
	}
	if now := queryValue[int](t, pool, `SELECT count(*) FROM principals`); now != accounts {
		t.Errorf("%d accounts were created for projects that do not exist", now-accounts)
	}
}

// Two replicas that create the last allowed resource at the same time must not
// both succeed.
func TestControlPlaneQuotasHoldUnderConcurrency(t *testing.T) {
	fixture := newControlPlaneFixture(t)
	ctx := context.Background()
	budgets := &budgetFixture{tenant: fixture.tenant, pool: fixture.pool}
	var err error
	if budgets.budgets, err = budget.New(fixture.pool); err != nil {
		t.Fatal(err)
	}
	keyOwner := seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract)
	for _, quota := range []struct {
		name   string
		limit  int
		count  string
		create func() error
	}{
		{"service accounts", controlplane.MaxActiveServiceAccountsPerProject, `SELECT count(*) FROM project_memberships`, func() error {
			return fixture.createServiceAccount(ctx, fixture.serviceAccount())
		}},
		{"API keys", controlplane.MaxActiveAPIKeysPerProject, `SELECT count(*) FROM api_key_credentials`, func() error {
			_, err := fixture.createAPIKey(ctx, keyOwner, nil)
			return err
		}},
		{"budgets", budget.MaxActivePoliciesPerProject, `SELECT count(*) FROM hard_budget_policies`, func() error {
			return budgets.createPolicy(ctx, budget.WindowDaily)
		}},
	} {
		t.Run(quota.name, func(t *testing.T) {
			for queryValue[int](t, fixture.pool, quota.count) < quota.limit-1 {
				if err := quota.create(); err != nil {
					t.Fatalf("create below the limit: %v", err)
				}
			}
			created := 0
			contenders := slices.Repeat([]func() error{quota.create}, 6)
			for _, err := range collide(t, fixture.pool, "projects WHERE id = '"+fixture.projectID+"'", contenders...) {
				switch {
				case err == nil:
					created++
				case !errors.Is(err, controlplane.ErrQuotaExceeded) && !errors.Is(err, budget.ErrQuotaExceeded):
					t.Errorf("create at the limit: %v, want a quota error", err)
				}
			}
			if stored := queryValue[int](t, fixture.pool, quota.count); created != 1 || stored != quota.limit {
				t.Fatalf("created %d of the last slot, stored %d, want 1 and %d", created, stored, quota.limit)
			}
		})
	}
}

// Only what a project uses now counts against its limits.
func TestControlPlaneQuotasCountActiveResourcesOfTheProject(t *testing.T) {
	fixture := newControlPlaneFixture(t)
	ctx := context.Background()
	owner := seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract)
	theirs := seedServiceAccount(t, fixture.pool, fixture.neighbour().tenant, identity.ActionInteract)
	for _, account := range []struct{ projectID, kind, state, membership string }{
		{fixture.otherProjectID, "service_account", "active", "active"},
		{fixture.projectID, "user", "active", "active"},
		{fixture.projectID, "service_account", "disabled", "active"},
		{fixture.projectID, "service_account", "active", "revoked"},
	} {
		execute(t, fixture.pool, `
			WITH principal AS (
				INSERT INTO principals (id, organization_id, kind, display_name, state, disabled_at)
				SELECT gen_random_uuid(), $1::uuid, $3::text, 'Principal', $4::text, CASE WHEN $4::text = 'disabled' THEN now() END
				FROM generate_series(1, $6)
				RETURNING id
			)
			INSERT INTO project_memberships (organization_id, project_id, principal_id, state, revoked_at)
			SELECT $1::uuid, $2::uuid, id, $5::text, CASE WHEN $5::text = 'revoked' THEN now() END FROM principal
		`, fixture.organizationID, account.projectID, account.kind, account.state, account.membership, controlplane.MaxActiveServiceAccountsPerProject)
	}
	for _, key := range []struct{ projectID, principalID, revoked, expires string }{
		{fixture.otherProjectID, theirs, "NULL", "NULL"},
		{fixture.projectID, owner, "now()", "NULL"},
		{fixture.projectID, owner, "NULL", "now() - interval '1 day'"},
	} {
		execute(t, fixture.pool, `
			INSERT INTO api_key_credentials (
				id, organization_id, project_id, principal_id, name, key_prefix, secret_hash, created_at, revoked_at, expires_at
			)
			SELECT id, $1::uuid, $2::uuid, $3::uuid, 'key', id, repeat('0', 64), now() - interval '2 days', `+key.revoked+`, `+key.expires+`
			FROM (SELECT translate(substr(md5(random()::text), 1, 16), '0189', 'ghij') AS id FROM generate_series(1, $4)) AS keys
		`, fixture.organizationID, key.projectID, key.principalID, controlplane.MaxActiveAPIKeysPerProject)
	}

	createKey := func(fixture *controlPlaneFixture, principalID string) error {
		return second(fixture.createAPIKey(ctx, principalID, nil))
	}
	if err := fixture.createServiceAccount(ctx, fixture.serviceAccount()); err != nil {
		t.Errorf("a service account next to unused ones and those of another project: %v", err)
	}
	if err := createKey(fixture, owner); err != nil {
		t.Errorf("a key next to unusable ones and those of another project: %v", err)
	}
	neighbour := fixture.neighbour()
	for name, err := range map[string]error{
		"service account": neighbour.createServiceAccount(ctx, neighbour.serviceAccount()),
		"key":             createKey(neighbour, theirs),
	} {
		if !errors.Is(err, controlplane.ErrQuotaExceeded) {
			t.Errorf("one %s more than allowed: %v, want ErrQuotaExceeded", name, err)
		}
	}
}

func TestControlPlaneCreatesNothingWithoutAnOwner(t *testing.T) {
	fixture := newControlPlaneFixture(t)
	ctx := context.Background()
	own := seedAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract)
	neighbours := seedNeighbours(t, fixture.pool, own)
	expect := func(name string, fixture *controlPlaneFixture, principalID string, account, key error) {
		t.Helper()
		if err := fixture.createServiceAccount(ctx, fixture.serviceAccount()); !errors.Is(err, account) {
			t.Errorf("%s: a new service account: %v, want %v", name, err, account)
		}
		if _, err := fixture.createAPIKey(ctx, principalID, nil, identity.ActionInteract); !errors.Is(err, key) {
			t.Errorf("%s: a new key: %v, want %v", name, err, key)
		}
	}
	stranger := *fixture
	stranger.organizationID = neighbours[2].organizationID
	expect("another organization", &stranger, own.principalID, controlplane.ErrNotFound, controlplane.ErrNotFound)
	expect("account of another project", fixture.neighbour(), neighbours[1].principalID, nil, controlplane.ErrNotFound)
	for _, withdrawal := range own.withdrawals() {
		var account, key error
		switch withdrawal.name {
		case "archived organization", "archived project":
			account, key = controlplane.ErrInactive, controlplane.ErrInactive
		case "disabled account", "revoked membership":
			key = controlplane.ErrInactive
		case "revoked action", "membership without the action":
			key = controlplane.ErrInvalidGrant
		}
		execute(t, fixture.pool, withdrawal.end)
		expect(withdrawal.name, fixture, own.principalID, account, key)
		execute(t, fixture.pool, withdrawal.renew)
	}
	for _, withdrawal := range own.elsewhere(neighbours) {
		execute(t, fixture.pool, withdrawal.end)
		expect(withdrawal.name+" of a neighbour", fixture, own.principalID, nil, nil)
		execute(t, fixture.pool, withdrawal.renew)
	}
	person := seedPrincipal(t, fixture.pool, fixture.tenant, identity.PrincipalUser)
	seedMembership(t, fixture.pool, fixture.tenant, person, identity.ActionInteract)
	if _, err := fixture.createAPIKey(ctx, person, nil); err == nil {
		t.Error("a person has got an API key")
	}
}

func TestControlPlaneKeepsProjectsApart(t *testing.T) {
	fixture := newControlPlaneFixture(t)
	ctx := context.Background()
	neighbour := fixture.neighbour()
	// The account belongs to both projects and may do other things in each of them.
	account := seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract)
	seedMembership(t, fixture.pool, neighbour.tenant, account, identity.ActionProjectAdmin)
	colleague := seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionEmbed)
	foreigner := seedServiceAccount(t, fixture.pool, neighbour.tenant, identity.ActionEmbed)
	seedMembership(t, fixture.pool, fixture.tenant, seedPrincipal(t, fixture.pool, fixture.tenant, identity.PrincipalUser))
	key, spare := fixture.mustCreateAPIKey(t, account), fixture.mustCreateAPIKey(t, account)
	colleagueKey := fixture.mustCreateAPIKey(t, colleague)
	neighbour.mustCreateAPIKey(t, account)
	neighbour.mustCreateAPIKey(t, foreigner)

	everything := controlplane.PageRequest{Limit: 100}
	accounts, err := fixture.controlPlane.ListServiceAccountsPage(ctx, fixture.organizationID, fixture.projectID, everything)
	listed := map[string][]identity.Action{}
	for _, item := range accounts.Data {
		if item.Membership.ProjectID != fixture.projectID {
			t.Errorf("listed a membership of project %s", item.Membership.ProjectID)
		}
		listed[item.Principal.ID] = item.Membership.Actions
	}
	if want := map[string][]identity.Action{account: {identity.ActionInteract}, colleague: {identity.ActionEmbed}}; err != nil || !reflect.DeepEqual(listed, want) {
		t.Errorf("ListServiceAccountsPage() = %v, %v, want %v", listed, err, want)
	}
	if page, err := fixture.controlPlane.ListServiceAccountsPage(ctx, uuid.New().String(), fixture.projectID, everything); err != nil || len(page.Data) != 0 {
		t.Errorf("another organization can list %d service accounts, %v", len(page.Data), err)
	}
	keys, err := fixture.controlPlane.ListAPIKeysPage(ctx, fixture.projectID, true, everything)
	ids := map[string]bool{}
	for _, item := range keys.Data {
		ids[item.ID] = true
	}
	if want := map[string]bool{key.Credential.ID: true, spare.Credential.ID: true, colleagueKey.Credential.ID: true}; err != nil || !maps.Equal(ids, want) {
		t.Errorf("ListAPIKeysPage() = %v, %v, want %v", ids, err, want)
	}

	if membership, err := fixture.controlPlane.GetMembership(ctx, fixture.projectID, account); err != nil ||
		membership.ProjectID != fixture.projectID || !slices.Equal(membership.Actions, []identity.Action{identity.ActionInteract}) {
		t.Errorf("GetMembership() = %+v, %v", membership, err)
	}
	for _, projectID := range []string{fixture.projectID, neighbour.projectID} {
		if project, err := fixture.controlPlane.GetProject(ctx, fixture.organizationID, projectID); err != nil || project.ID != projectID {
			t.Errorf("GetProject() = %+v, %v", project, err)
		}
	}
	for name, err := range map[string]error{
		"membership of another project's account": second(fixture.controlPlane.GetMembership(ctx, fixture.projectID, foreigner)),
		"project of another organization":         second(fixture.controlPlane.GetProject(ctx, uuid.New().String(), fixture.projectID)),
		"unknown key": fixture.controlPlane.RevokeAPIKeyAudited(ctx, fixture.projectID, "unknown",
			fixture.event("api_key.revoked", "api_key", "unknown")),
	} {
		if !errors.Is(err, controlplane.ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", name, err)
		}
	}
	principal, err := identity.APIKeyAuthenticator{Store: fixture.controlPlane, Peppers: testPeppers}.Authenticate(ctx, key.Plaintext)
	if err != nil || principal.ProjectID != fixture.projectID || principal.ID != account || !slices.Equal(principal.Actions, []identity.Action{identity.ActionInteract}) {
		t.Errorf("Authenticate() = %+v, %v", principal, err)
	}

	otherKeys := bystanders(t, fixture.pool, "api_key_credentials", "id <> $1", key.Credential.ID)
	if err := fixture.controlPlane.UpdateAPIKeyLastUsed(ctx, fixture.projectID, key.Credential.ID); err != nil {
		t.Fatal(err)
	}
	if err := neighbour.controlPlane.UpdateAPIKeyLastUsed(ctx, neighbour.projectID, colleagueKey.Credential.ID); err != nil {
		t.Fatal(err)
	}
	otherKeys("the use of a key")
	if err := fixture.controlPlane.RevokeAPIKeyAudited(ctx, fixture.projectID, key.Credential.ID,
		fixture.event("api_key.revoked", "api_key", key.Credential.ID)); err != nil {
		t.Fatal(err)
	}
	otherKeys("the revocation of a key")

	var unchanged []func(string)
	for _, table := range []string{"project_memberships", "project_membership_actions", "api_key_credentials"} {
		unchanged = append(unchanged, bystanders(t, fixture.pool, table, "NOT (project_id = $1::uuid AND principal_id = $2::uuid)", fixture.projectID, account))
	}
	if _, err := fixture.controlPlane.RevokeMembershipAudited(ctx, fixture.projectID, account,
		fixture.event("service_account.revoked", "service_account", account)); err != nil {
		t.Fatal(err)
	}
	for _, check := range unchanged {
		check("the end of a membership")
	}
}

func TestAPIKeyEndsWithWhatItBelongsTo(t *testing.T) {
	fixture := newControlPlaneFixture(t)
	ctx := context.Background()
	principalID := seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract)
	key := fixture.mustCreateAPIKey(t, principalID)
	own := account{fixture.tenant, principalID, key.Credential.ID, identity.ActionInteract}
	authenticator := identity.APIKeyAuthenticator{Store: fixture.controlPlane, Peppers: testPeppers}
	works := func(name string) {
		t.Helper()
		if principal, err := authenticator.Authenticate(ctx, key.Plaintext); err != nil || !slices.Equal(principal.Actions, []identity.Action{identity.ActionInteract}) {
			t.Errorf("%s: Authenticate() = %+v, %v", name, principal, err)
		}
	}
	for _, withdrawal := range own.elsewhere(seedNeighbours(t, fixture.pool, own)) {
		execute(t, fixture.pool, withdrawal.end)
		works(withdrawal.name + " of a neighbour")
		execute(t, fixture.pool, withdrawal.renew)
	}
	for _, withdrawal := range own.withdrawals() {
		want := identity.ErrCredentialRevoked
		switch withdrawal.name {
		case "expired key":
			want = identity.ErrCredentialExpired
		case "revoked action", "membership without the action", "key without the action":
			want = nil // the key stays valid, without any rights
		}
		execute(t, fixture.pool, withdrawal.end)
		if principal, err := authenticator.Authenticate(ctx, key.Plaintext); !errors.Is(err, want) || len(principal.Actions) != 0 {
			t.Errorf("%s: Authenticate() = %+v, %v, want %v", withdrawal.name, principal, err, want)
		}
		execute(t, fixture.pool, withdrawal.renew)
		works(withdrawal.name + ", renewed")
	}
}

func TestAPIKeyDoesNotOutliveItsAccount(t *testing.T) {
	fixture := newControlPlaneFixture(t)
	ctx := context.Background()
	principalID := seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract)
	results := collide(t, fixture.pool, "project_memberships WHERE principal_id = '"+principalID+"'",
		func() error { return second(fixture.createAPIKey(ctx, principalID, nil)) },
		func() error {
			return second(fixture.controlPlane.RevokeMembershipAudited(ctx, fixture.projectID, principalID,
				fixture.event("service_account.revoked", "service_account", principalID)))
		},
	)
	if results[0] != nil && !errors.Is(results[0], controlplane.ErrInactive) || results[1] != nil {
		t.Errorf("errors = %v, want none, or ErrInactive for the key", results)
	}
	if active := queryValue[int](t, fixture.pool, `SELECT count(*) FROM api_key_credentials WHERE revoked_at IS NULL`); active != 0 {
		t.Error("the account is deactivated, and its new key is not")
	}
}

func TestControlPlanePagesListEveryRowOnce(t *testing.T) {
	fixture := newControlPlaneFixture(t)
	ctx := context.Background()
	owner := seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract, identity.ActionEmbed)
	for range 10 {
		seedServiceAccount(t, fixture.pool, fixture.tenant)
		fixture.mustCreateAPIKey(t, owner)
	}
	revoked := fixture.mustCreateAPIKey(t, owner)
	if err := fixture.controlPlane.RevokeAPIKeyAudited(ctx, fixture.projectID, revoked.Credential.ID,
		fixture.event("api_key.revoked", "api_key", revoked.Credential.ID)); err != nil {
		t.Fatal(err)
	}
	// Rows of the same instant are told apart by their id.
	execute(t, fixture.pool, `UPDATE project_memberships SET created_at = '2026-01-01 00:00:00+00'`)
	execute(t, fixture.pool, `UPDATE api_key_credentials SET created_at = '2026-01-01 00:00:00+00', expires_at = NULL`)

	listAccounts := func(request controlplane.PageRequest) ([]string, *controlplane.PageCursor, error) {
		page, err := fixture.controlPlane.ListServiceAccountsPage(ctx, fixture.organizationID, fixture.projectID, request)
		ids := make([]string, 0, len(page.Data))
		for _, account := range page.Data {
			if account.Principal.ID == owner && !slices.Equal(account.Membership.Actions, []identity.Action{identity.ActionEmbed, identity.ActionInteract}) {
				t.Errorf("listed actions = %v", account.Membership.Actions)
			}
			ids = append(ids, account.Principal.ID)
		}
		return ids, page.NextCursor, err
	}
	listKeys := func(includeRevoked bool) func(controlplane.PageRequest) ([]string, *controlplane.PageCursor, error) {
		return func(request controlplane.PageRequest) ([]string, *controlplane.PageCursor, error) {
			page, err := fixture.controlPlane.ListAPIKeysPage(ctx, fixture.projectID, includeRevoked, request)
			ids := make([]string, 0, len(page.Data))
			for _, key := range page.Data {
				ids = append(ids, key.ID)
			}
			return ids, page.NextCursor, err
		}
	}
	for name, test := range map[string]struct {
		list func(controlplane.PageRequest) ([]string, *controlplane.PageCursor, error)
		want int
	}{
		"service accounts": {listAccounts, 11},
		"active keys":      {listKeys(false), 10},
		"all keys":         {listKeys(true), 11},
	} {
		for _, limit := range []int{1, 4, 10, 11, 100} {
			seen := map[string]bool{}
			request := controlplane.PageRequest{Limit: limit}
			for {
				ids, cursor, err := test.list(request)
				if err != nil {
					t.Fatalf("%s with limit %d: %v", name, limit, err)
				}
				for _, id := range ids {
					if seen[id] {
						t.Fatalf("%s with limit %d: %s is listed twice", name, limit, id)
					}
					seen[id] = true
				}
				if cursor == nil {
					break
				}
				request.BeforeCreatedAt, request.BeforeID = &cursor.CreatedAt, cursor.ID
			}
			if len(seen) != test.want {
				t.Errorf("%s with limit %d: listed %d, want %d", name, limit, len(seen), test.want)
			}
		}
	}
}

func TestAPIKeyNeverExceedsItsMembership(t *testing.T) {
	fixture := newControlPlaneFixture(t)
	ctx := context.Background()
	principalID := seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract, identity.ActionFileRead)
	authenticator := identity.APIKeyAuthenticator{Store: fixture.controlPlane, Peppers: testPeppers}

	inherited := fixture.mustCreateAPIKey(t, principalID)
	principal, err := authenticator.Authenticate(ctx, inherited.Plaintext)
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	if principal.ID != principalID || principal.OrganizationID != fixture.organizationID || !slices.Equal(principal.Roles, []string{"developer"}) {
		t.Fatalf("principal = %+v", principal)
	}
	if err := principal.Authorize(fixture.projectID, identity.ActionFileRead); err != nil {
		t.Fatalf("a key without explicit actions did not get those of the membership: %v", err)
	}
	if err := principal.Authorize(fixture.otherProjectID, identity.ActionFileRead); !errors.Is(err, identity.ErrWrongProject) {
		t.Fatalf("Authorize(other project) error = %v, want ErrWrongProject", err)
	}

	for name, create := range map[string]func() error{
		"action": func() error { return second(fixture.createAPIKey(ctx, principalID, nil, identity.ActionFileWrite)) },
		"role":   func() error { return second(fixture.createAPIKey(ctx, principalID, []string{"administrator"})) },
	} {
		if err := create(); !errors.Is(err, controlplane.ErrInvalidGrant) {
			t.Errorf("create a key with another %s: %v, want ErrInvalidGrant", name, err)
		}
	}
	if _, err := fixture.createAPIKey(ctx, uuid.New().String(), nil); !errors.Is(err, controlplane.ErrNotFound) {
		t.Errorf("create a key for an unknown principal: %v, want ErrNotFound", err)
	}

	execute(t, fixture.pool, `
		UPDATE project_membership_actions SET revoked_at = clock_timestamp()
		WHERE principal_id = $1::uuid AND action = $2
	`, principalID, identity.ActionFileRead)
	if principal, err = authenticator.Authenticate(ctx, inherited.Plaintext); err != nil || !slices.Equal(principal.Actions, []identity.Action{identity.ActionInteract}) {
		t.Fatalf("after an action was revoked: actions = %v, %v", principal.Actions, err)
	}
}

// A client drops its key when it is told that the key is invalid, so a lookup
// that fails must never look like that.
func TestAPIKeyLookupFailureIsNotAnInvalidKey(t *testing.T) {
	fixture := newControlPlaneFixture(t, withConnections(1))
	ctx := context.Background()
	key := fixture.mustCreateAPIKey(t, seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract))
	authenticator := identity.APIKeyAuthenticator{Store: fixture.controlPlane, Peppers: testPeppers}
	lookupFailed := func(name string, err error) {
		t.Helper()
		if err == nil || errors.Is(err, identity.ErrInvalidAPIKey) || errors.Is(err, identity.ErrCredentialNotFound) {
			t.Errorf("Authenticate(%s) error = %v, want a lookup failure", name, err)
		}
	}

	connection, err := fixture.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hurried, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	lookupFailed("no free connection", second(authenticator.Authenticate(hurried, key.Plaintext)))
	connection.Release()

	if _, err := authenticator.Authenticate(ctx, key.Plaintext); err != nil {
		t.Fatalf("Authenticate(valid key) error = %v", err)
	}
	execute(t, fixture.pool, `DELETE FROM api_key_credentials`)
	if _, err := authenticator.Authenticate(ctx, key.Plaintext); !errors.Is(err, identity.ErrInvalidAPIKey) && !errors.Is(err, identity.ErrCredentialNotFound) {
		t.Fatalf("Authenticate(deleted key) error = %v, want an invalid key", err)
	}
	fixture.pool.Close()
	lookupFailed("closed pool", second(authenticator.Authenticate(ctx, key.Plaintext)))
}

func TestRevocationIsFinalAndAuditedOnce(t *testing.T) {
	fixture := newControlPlaneFixture(t)
	ctx := context.Background()
	principalID := seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract, identity.ActionEmbed)
	execute(t, fixture.pool, `UPDATE project_membership_actions SET revoked_at = clock_timestamp() WHERE action = $1`, identity.ActionEmbed)
	authenticator := identity.APIKeyAuthenticator{Store: fixture.controlPlane, Peppers: testPeppers}
	first := fixture.mustCreateAPIKey(t, principalID)
	second := fixture.mustCreateAPIKey(t, principalID)
	events := func(kind string) int {
		return queryValue[int](t, fixture.pool, `SELECT count(*) FROM audit_events WHERE kind = $1`, kind)
	}

	revokeKey := func(projectID string) error {
		return fixture.controlPlane.RevokeAPIKeyAudited(ctx, projectID, first.Credential.ID, fixture.event("api_key.revoked", "api_key", first.Credential.ID))
	}
	if err := revokeKey(fixture.otherProjectID); !errors.Is(err, controlplane.ErrNotFound) {
		t.Fatalf("revoke from another project: %v, want ErrNotFound", err)
	}
	for range 2 {
		if err := revokeKey(fixture.projectID); err != nil {
			t.Fatalf("RevokeAPIKeyAudited() error = %v", err)
		}
	}
	if _, err := authenticator.Authenticate(ctx, first.Plaintext); !errors.Is(err, identity.ErrCredentialRevoked) {
		t.Fatalf("Authenticate(revoked key) error = %v, want ErrCredentialRevoked", err)
	}

	// It stays visible since when a right is gone.
	earlier := []func(string){
		bystanders(t, fixture.pool, "api_key_credentials", "revoked_at IS NOT NULL AND id = $1", first.Credential.ID),
		bystanders(t, fixture.pool, "project_membership_actions", "revoked_at IS NOT NULL AND action = $1", identity.ActionEmbed),
	}
	revokeAccount := func() (controlplane.Membership, error) {
		return fixture.controlPlane.RevokeMembershipAudited(ctx, fixture.projectID, principalID,
			fixture.event("service_account.revoked", "service_account", principalID))
	}
	for range 2 {
		if membership, err := revokeAccount(); err != nil || membership.RevokedAt == nil || len(membership.Actions) != 0 {
			t.Fatalf("RevokeMembershipAudited() = %+v, %v", membership, err)
		}
	}
	for _, unchanged := range earlier {
		unchanged("the end of the account")
	}
	if _, err := authenticator.Authenticate(ctx, second.Plaintext); !errors.Is(err, identity.ErrCredentialRevoked) {
		t.Fatalf("Authenticate(revoked account) error = %v, want ErrCredentialRevoked", err)
	}
	if _, err := fixture.createAPIKey(ctx, principalID, nil); !errors.Is(err, controlplane.ErrInactive) {
		t.Fatalf("create a key for a revoked account: %v, want ErrInactive", err)
	}
	// Even a renewed membership must not bring an old key back.
	execute(t, fixture.pool, `UPDATE project_memberships SET state = 'active', revoked_at = NULL WHERE principal_id = $1::uuid`, principalID)
	if _, err := authenticator.Authenticate(ctx, second.Plaintext); !errors.Is(err, identity.ErrCredentialRevoked) {
		t.Fatalf("Authenticate(renewed account) error = %v, want ErrCredentialRevoked", err)
	}
	if keys, accounts := events("api_key.revoked"), events("service_account.revoked"); keys != 1 || accounts != 1 {
		t.Fatalf("audit events for keys, accounts = %d, %d, want one each", keys, accounts)
	}
}

func TestAPIKeyUseIsWrittenOncePerMinute(t *testing.T) {
	counter := &statementCounter{}
	fixture := newControlPlaneFixture(t, counter.attach)
	key := fixture.mustCreateAPIKey(t, seedServiceAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract))
	touch := func(ctx context.Context) error {
		return fixture.controlPlane.UpdateAPIKeyLastUsed(ctx, fixture.projectID, key.Credential.ID)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := touch(canceled); err == nil {
		t.Fatal("a failed update was not reported")
	}
	counter.count.Store(0)
	for range 50 {
		if err := touch(context.Background()); err != nil {
			t.Fatalf("UpdateAPIKeyLastUsed() error = %v", err)
		}
	}
	if statements := counter.count.Load(); statements != 1 {
		t.Fatalf("50 uses took %d statements, want 1", statements)
	}
	lastUse := func() time.Time {
		return queryValue[time.Time](t, fixture.pool, `SELECT last_used_at FROM api_key_credentials`)
	}
	touchElsewhere := func() {
		t.Helper()
		otherServer, err := controlplane.New(fixture.pool)
		if err != nil {
			t.Fatal(err)
		}
		if err := otherServer.UpdateAPIKeyLastUsed(context.Background(), fixture.projectID, key.Credential.ID); err != nil {
			t.Fatal(err)
		}
	}
	first := lastUse()
	touchElsewhere()
	if again := lastUse(); !again.Equal(first) {
		t.Fatalf("another server wrote %v after %v", again, first)
	}
	execute(t, fixture.pool, `UPDATE api_key_credentials SET last_used_at = last_used_at - interval '2 minutes'`)
	touchElsewhere()
	if again := lastUse(); !again.After(first) {
		t.Fatalf("last use = %v, want one after %v", again, first)
	}
}
