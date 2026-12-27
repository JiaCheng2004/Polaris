package projects

import (
	"fmt"
	"net/http"
	"slices"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/durable/controlplane"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/gin-gonic/gin"
)

// account is a service account as callers see it.
type account struct {
	ID             string            `json:"id"`
	OrganizationID string            `json:"organization_id"`
	ProjectID      string            `json:"project_id"`
	DisplayName    string            `json:"display_name"`
	Roles          []string          `json:"roles"`
	Actions        []identity.Action `json:"actions"`
	Version        int64             `json:"version"`
	CreatedAt      time.Time         `json:"created_at"`
	RevokedAt      *time.Time        `json:"revoked_at"`
}

func describeAccount(stored controlplane.ServiceAccount) account {
	principal, membership := stored.Principal, stored.Membership
	return account{
		ID: principal.ID, OrganizationID: principal.OrganizationID, ProjectID: membership.ProjectID, DisplayName: principal.DisplayName,
		Roles: endpoint.Slice(membership.Roles), Actions: endpoint.Slice(membership.Actions),
		Version: membership.Version, CreatedAt: principal.CreatedAt.UTC(), RevokedAt: endpoint.UTC(membership.RevokedAt),
	}
}

// CreateServiceAccount handles POST /v1/service-accounts. Without a list of actions, the
// account may do everything but administer the project.
func (h *Handler) CreateServiceAccount(c *gin.Context) error {
	var request struct {
		DisplayName string            `json:"display_name"`
		Roles       []string          `json:"roles"`
		Actions     []identity.Action `json:"actions"`
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	displayName, err := name("display_name", request.DisplayName)
	if err != nil {
		return err
	}
	if err := checkGrants(request.Roles, request.Actions); err != nil {
		return err
	}
	if request.Actions == nil {
		request.Actions = slices.DeleteFunc(identity.AllActions(), func(action identity.Action) bool { return action == identity.ActionProjectAdmin })
	}
	slices.Sort(request.Roles)
	slices.Sort(request.Actions)

	who, id, createdAt := middleware.GetAuthContext(c), uuid.New().String(), now()
	wanted := controlplane.ServiceAccount{
		Principal: controlplane.PrincipalRecord{
			ID: id, OrganizationID: who.OrganizationID, Kind: identity.PrincipalServiceAccount,
			DisplayName: displayName, Version: 1, CreatedAt: createdAt,
		},
		Membership: controlplane.Membership{
			OrganizationID: who.OrganizationID, ProjectID: who.ProjectID, PrincipalID: id,
			Roles: request.Roles, Actions: request.Actions, Version: 1, CreatedAt: createdAt,
		},
	}
	document := describeAccount(wanted)
	change := event(c, "service_account.created", "service_account", id, map[string]any{
		"display_name": displayName, "roles": document.Roles, "actions": document.Actions,
	})
	return created(c, document, false, func(completion durableidempotency.Completion) error {
		_, err := h.deps.Directory.CreateServiceAccountIdempotent(c.Request.Context(), wanted, change, completion)
		return err
	})
}

// ListServiceAccounts handles GET /v1/service-accounts, newest first.
func (h *Handler) ListServiceAccounts(c *gin.Context) error {
	wanted, err := page(c, func(id string) bool { _, ok := canonicalUUID(id); return ok })
	if err != nil {
		return err
	}
	who, ctx := middleware.GetAuthContext(c), c.Request.Context()
	found, err := h.deps.Directory.ListServiceAccountsPage(ctx, who.OrganizationID, who.ProjectID, wanted)
	if err != nil {
		return failure(ctx, err)
	}
	answer := endpoint.Page[account]{Object: "list", Data: []account{}, HasMore: found.HasMore, NextCursor: nextCursor(found.NextCursor)}
	for _, stored := range found.Data {
		answer.Data = append(answer.Data, describeAccount(stored))
	}
	c.JSON(http.StatusOK, answer)
	return nil
}

// RevokeServiceAccount handles DELETE /v1/service-accounts/:id, which also revokes the
// keys of the account.
func (h *Handler) RevokeServiceAccount(c *gin.Context) error {
	id, ok := canonicalUUID(c.Param("id"))
	if !ok {
		return apierror.InvalidRequest("invalid_service_account_id", "id", "The ID of a service account must be a UUID.")
	}
	who, ctx := middleware.GetAuthContext(c), c.Request.Context()
	if id == who.PrincipalID {
		return apierror.InvalidRequest("self_revocation_forbidden", "id", "A service account cannot revoke itself.")
	}
	if _, err := h.deps.Directory.RevokeMembershipAudited(ctx, who.ProjectID, id, event(c, "service_account.revoked", "service_account", id, nil)); err != nil {
		return failure(ctx, err)
	}
	c.Status(http.StatusNoContent)
	return nil
}

// checkGrants checks what a new account or key is to get. An empty list of actions is
// refused, because a caller could mean nothing by it as well as the default.
func checkGrants(roles []string, actions []identity.Action) error {
	if err := checkList("roles", roles, controlplane.ValidRole,
		fmt.Sprintf("A role must consist of 1 to %d ASCII letters, digits, and _.:/- and begin with a letter or digit.", controlplane.MaxRoleChars)); err != nil {
		return err
	}
	if actions != nil && len(actions) == 0 {
		return apierror.InvalidRequest("invalid_actions", "actions", "Field 'actions' must name at least one action. Leave it out for the default.")
	}
	return checkList("actions", actions, identity.Action.Valid, "Every action must be one of the project actions.")
}

func checkList[T ~string](field string, values []T, valid func(T) bool, rule string) error {
	if len(values) > controlplane.MaxGrantItems {
		return apierror.InvalidRequest("too_many_"+field, field, fmt.Sprintf("Field '%s' must not have more than %d entries.", field, controlplane.MaxGrantItems))
	}
	for index, value := range values {
		if !valid(value) {
			return apierror.InvalidRequest("invalid_"+field, field, rule)
		}
		if slices.Contains(values[:index], value) {
			return apierror.InvalidRequest("duplicate_"+field, field, fmt.Sprintf("Field '%s' must not name an entry twice.", field))
		}
	}
	return nil
}
