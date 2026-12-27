// Package projects serves the control plane of production: what the administrators of a
// project manage in PostgreSQL. A caller always acts on the project of its credential;
// no request can name another one.
//
//	handler.go  the project, who the caller is, and what becomes of failures
//	create.go   creations, which take effect once for an Idempotency-Key
//	accounts.go service accounts and what they may do
//	keys.go     API keys of service accounts
//	budgets.go  hard budgets
package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	durableaudit "github.com/JiaCheng2004/Polaris/internal/durable/audit"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/durable/controlplane"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/gin-gonic/gin"
)

// Directory keeps projects, their service accounts, and the keys of these. Every change
// is stored together with its audit event.
type Directory interface {
	GetProject(ctx context.Context, organizationID, projectID string) (controlplane.Project, error)
	GetMembership(ctx context.Context, projectID, principalID string) (controlplane.Membership, error)
	CreateServiceAccountIdempotent(ctx context.Context, account controlplane.ServiceAccount, event durableaudit.Event, completion durableidempotency.Completion) (controlplane.ServiceAccount, error)
	ListServiceAccountsPage(ctx context.Context, organizationID, projectID string, page controlplane.PageRequest) (controlplane.ServiceAccountPage, error)
	RevokeMembershipAudited(ctx context.Context, projectID, principalID string, event durableaudit.Event) (controlplane.Membership, error)
	CreateAPIKeyIdempotent(ctx context.Context, credential identity.APIKeyCredential, event durableaudit.Event, completion durableidempotency.Completion) error
	ListAPIKeysPage(ctx context.Context, projectID string, includeRevoked bool, page controlplane.PageRequest) (controlplane.APIKeyPage, error)
	RevokeAPIKeyAudited(ctx context.Context, projectID, credentialID string, event durableaudit.Event) error
}

// Budgets keeps the hard budgets of projects. Every change is stored together with its
// audit event.
type Budgets interface {
	CreatePolicyIdempotent(ctx context.Context, policy budget.Policy, event durableaudit.Event, completion durableidempotency.Completion) error
	ListPolicyUsage(ctx context.Context, organizationID, projectID string, at time.Time) ([]budget.PolicyUsage, error)
	UpdatePolicyAudited(ctx context.Context, policy budget.Policy, expectedVersion int64, event durableaudit.Event) (budget.Policy, error)
	ArchivePolicyAudited(ctx context.Context, organizationID, projectID, policyID string, expectedVersion int64, event durableaudit.Event) error
}

// Deps is what a Handler needs from the process. Only Principal works without the
// repositories.
type Deps struct {
	Runtime   *gwruntime.Holder
	Directory Directory
	Budgets   Budgets
}

// Handler serves the control plane of the caller's project.
type Handler struct{ deps Deps }

// New returns a Handler.
func New(deps Deps) *Handler { return &Handler{deps: deps} }

// Project handles GET /v1/project.
func (h *Handler) Project(c *gin.Context) error {
	who, ctx := middleware.GetAuthContext(c), c.Request.Context()
	project, err := h.deps.Directory.GetProject(ctx, who.OrganizationID, who.ProjectID)
	if err != nil {
		return failure(ctx, err)
	}
	c.JSON(http.StatusOK, struct {
		ID             string     `json:"id"`
		OrganizationID string     `json:"organization_id"`
		Slug           string     `json:"slug"`
		Name           string     `json:"name"`
		Version        int64      `json:"version"`
		CreatedAt      time.Time  `json:"created_at"`
		ArchivedAt     *time.Time `json:"archived_at"`
	}{project.ID, project.OrganizationID, project.Slug, project.Name, project.Version, project.CreatedAt.UTC(), endpoint.UTC(project.ArchivedAt)})
	return nil
}

// Principal handles GET /v1/auth/me, in every authentication mode.
func (h *Handler) Principal(c *gin.Context) error {
	who := middleware.GetAuthContext(c)
	c.JSON(http.StatusOK, struct {
		Object         string                 `json:"object"`
		Authenticated  bool                   `json:"authenticated"`
		OrganizationID string                 `json:"organization_id"`
		ProjectID      string                 `json:"project_id"`
		PrincipalID    string                 `json:"principal_id"`
		PrincipalKind  identity.PrincipalKind `json:"principal_kind"`
		CredentialID   string                 `json:"credential_id"`
		KeyPrefix      string                 `json:"key_prefix"`
		Roles          []string               `json:"roles"`
		Actions        []identity.Action      `json:"actions"`
		AuthMode       string                 `json:"auth_mode"`
		TokenSource    string                 `json:"token_source"`
	}{
		"principal", who.Mode != "" && who.TokenSource != "anonymous",
		who.OrganizationID, who.ProjectID, who.PrincipalID, who.PrincipalKind, who.KeyID, who.KeyPrefix,
		endpoint.Slice(who.Roles), endpoint.Slice(who.Actions), who.Mode, who.TokenSource,
	})
	return nil
}

// event describes a change for the audit trail.
func event(c *gin.Context, kind, resourceType, resourceID string, metadata map[string]any) durableaudit.Event {
	who := middleware.GetAuthContext(c)
	var encoded json.RawMessage
	if metadata != nil {
		encoded, _ = json.Marshal(metadata)
	}
	return durableaudit.Event{
		OrganizationID: who.OrganizationID, ProjectID: who.ProjectID,
		RequestID: middleware.GetRequestID(c), ActorKeyID: who.KeyID,
		Kind: kind, ResourceType: resourceType, ResourceID: resourceID, Metadata: encoded,
	}
}

// name returns the name of a new resource without surrounding space.
func name(field, value string) (string, error) {
	value = strings.TrimSpace(value)
	if !controlplane.ValidName(value) {
		return "", apierror.InvalidRequest("invalid_"+field, field, "Field '"+field+"' must contain 1 to 200 characters and no control characters.")
	}
	return value, nil
}

// canonicalUUID returns the usual spelling of an ID. The database would accept others,
// so comparisons have to be made with this one.
func canonicalUUID(value string) (string, bool) {
	id, err := uuid.Parse(strings.TrimSpace(value))
	return id.String(), err == nil
}

// now is the current time as PostgreSQL stores it.
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// page reads which part of a list the request asks for.
func page(c *gin.Context, validID func(string) bool) (controlplane.PageRequest, error) {
	limit, err := endpoint.QueryLimit(c, controlplane.DefaultPageSize, controlplane.MaxPageSize)
	if err != nil {
		return controlplane.PageRequest{}, err
	}
	cursor, err := endpoint.QueryCursor(c, validID)
	if cursor == nil || err != nil {
		return controlplane.PageRequest{Limit: limit}, err
	}
	return controlplane.PageRequest{Limit: limit, BeforeCreatedAt: &cursor.CreatedAt, BeforeID: cursor.ID}, nil
}

func nextCursor(cursor *controlplane.PageCursor) string {
	if cursor == nil {
		return ""
	}
	return endpoint.Cursor{CreatedAt: cursor.CreatedAt, ID: cursor.ID}.String()
}

// failure returns the canonical form of an error from a repository.
func failure(ctx context.Context, err error) error {
	conflict := func(code, param, message string) error {
		return apierror.NewError(http.StatusConflict, "conflict_error", code, param, message)
	}
	switch {
	case errors.Is(err, controlplane.ErrNotFound), errors.Is(err, budget.ErrNotFound):
		return apierror.NewError(http.StatusNotFound, "invalid_request_error", "resource_not_found", "", "The project resource was not found.")
	case errors.Is(err, budget.ErrWindowChange): // is an ErrConflict, too
		return apierror.InvalidRequest("budget_window_immutable", "window", "The window of a budget cannot be changed. Archive the budget and create another one.")
	case errors.Is(err, budget.ErrConflict):
		return conflict("resource_conflict", "expected_version", "The budget has changed since the expected version.")
	case errors.Is(err, controlplane.ErrConflict):
		return conflict("resource_conflict", "", "The project resource conflicts with an existing resource.")
	case errors.Is(err, controlplane.ErrInactive):
		return conflict("resource_inactive", "", "The project or the service account is no longer active.")
	case errors.Is(err, controlplane.ErrQuotaExceeded), errors.Is(err, budget.ErrQuotaExceeded):
		return conflict("project_resource_quota_exceeded", "", "The project has as many active resources of this kind as it may have. Revoke or archive one first.")
	case errors.Is(err, controlplane.ErrInvalidGrant):
		return apierror.InvalidRequest("invalid_grant", "", "A key can only have roles and actions of its service account.")
	case errors.Is(err, durableidempotency.ErrClaimLost):
		return conflict("idempotency_in_progress", "Idempotency-Key", "Another request with this Idempotency-Key has taken over.")
	default:
		return endpoint.StoreError(ctx, err)
	}
}
