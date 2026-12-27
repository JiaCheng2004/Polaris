package projects

import (
	"net/http"
	"slices"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/gin-gonic/gin"
)

// key is what callers see of an API key, new or old.
type key struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	ProjectID   string            `json:"project_id"`
	PrincipalID string            `json:"principal_id"`
	KeyPrefix   string            `json:"key_prefix"`
	Roles       []string          `json:"roles"`
	Actions     []identity.Action `json:"actions"`
	ExpiresAt   *time.Time        `json:"expires_at"`
}

// newKey is the only document with the key itself. Polaris stores a hash of it.
type newKey struct {
	key
	Key string `json:"key"`
}

type storedKey struct {
	key
	CreatedAt  time.Time  `json:"created_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// CreateAPIKey handles POST /v1/api-keys. A key gets the roles and actions of its
// service account that the request does not restrict.
func (h *Handler) CreateAPIKey(c *gin.Context) error {
	var request struct {
		Name        string            `json:"name"`
		PrincipalID string            `json:"principal_id"`
		Roles       []string          `json:"roles"`
		Actions     []identity.Action `json:"actions"`
		ExpiresAt   *time.Time        `json:"expires_at"`
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	keyName, err := name("name", request.Name)
	if err != nil {
		return err
	}
	principalID, ok := canonicalUUID(request.PrincipalID)
	if !ok {
		return apierror.InvalidRequest("invalid_principal_id", "principal_id", "Field 'principal_id' must be the ID of a service account.")
	}
	if err := checkGrants(request.Roles, request.Actions); err != nil {
		return err
	}
	var expiresAt *time.Time
	if request.ExpiresAt != nil {
		stored := request.ExpiresAt.UTC().Truncate(time.Microsecond)
		if !stored.After(time.Now()) {
			return apierror.InvalidRequest("invalid_expiry", "expires_at", "Field 'expires_at' must be in the future.")
		}
		expiresAt = &stored
	}

	who, ctx := middleware.GetAuthContext(c), c.Request.Context()
	if len(request.Roles) == 0 || request.Actions == nil {
		membership, err := h.deps.Directory.GetMembership(ctx, who.ProjectID, principalID)
		if err != nil {
			return failure(ctx, err)
		}
		if len(request.Roles) == 0 {
			request.Roles = membership.Roles
		}
		if request.Actions == nil {
			request.Actions = membership.Actions
		}
	}
	slices.Sort(request.Roles)
	slices.Sort(request.Actions)

	generated, err := h.generate(c, identity.APIKeyCredential{
		Name: keyName, OrganizationID: who.OrganizationID, ProjectID: who.ProjectID, PrincipalID: principalID,
		Roles: request.Roles, Actions: request.Actions, ExpiresAt: expiresAt,
	})
	if err != nil {
		return err
	}
	credential := generated.Credential
	document := newKey{
		Key: generated.Plaintext, ID: credential.ID, Name: credential.Name, ProjectID: credential.ProjectID, PrincipalID: credential.PrincipalID, KeyPrefix: credential.KeyPrefix,
		Roles: endpoint.Slice(credential.Roles), Actions: endpoint.Slice(credential.Actions), ExpiresAt: credential.ExpiresAt,
	}
	change := event(c, "api_key.created", "api_key", credential.ID, map[string]any{
		"name": credential.Name, "principal_id": credential.PrincipalID, "key_prefix": credential.KeyPrefix,
		"roles": document.Roles, "actions": document.Actions, "expires_at": credential.ExpiresAt,
	})
	return created(c, document, true, func(completion durableidempotency.Completion) error {
		return h.deps.Directory.CreateAPIKeyIdempotent(ctx, credential, change, completion)
	})
}

func (h *Handler) generate(c *gin.Context, credential identity.APIKeyCredential) (identity.GeneratedAPIKey, error) {
	snapshot, err := endpoint.Snapshot(c, h.deps.Runtime)
	if err != nil {
		return identity.GeneratedAPIKey{}, err
	}
	settings := snapshot.Config.Auth.APIKeys
	peppers, err := identity.NewPepperSet(settings.ActivePepperID, settings.Peppers)
	if err != nil {
		return identity.GeneratedAPIKey{}, err
	}
	defer identity.ClearPepperSet(&peppers)
	return identity.GenerateAPIKey(nil, snapshot.Config.Deployment.Environment, peppers, credential)
}

// ListAPIKeys handles GET /v1/api-keys, newest first.
func (h *Handler) ListAPIKeys(c *gin.Context) error {
	includeRevoked, err := endpoint.QueryBool(c, "include_revoked")
	if err != nil {
		return err
	}
	wanted, err := page(c, identity.ValidCredentialID)
	if err != nil {
		return err
	}
	who, ctx := middleware.GetAuthContext(c), c.Request.Context()
	found, err := h.deps.Directory.ListAPIKeysPage(ctx, who.ProjectID, includeRevoked, wanted)
	if err != nil {
		return failure(ctx, err)
	}
	answer := endpoint.Page[storedKey]{Object: "list", Data: []storedKey{}, HasMore: found.HasMore, NextCursor: nextCursor(found.NextCursor)}
	for _, stored := range found.Data {
		answer.Data = append(answer.Data, storedKey{
			ID: stored.ID, Name: stored.Name, ProjectID: stored.ProjectID, PrincipalID: stored.PrincipalID, KeyPrefix: stored.KeyPrefix,
			Roles: endpoint.Slice(stored.Roles), Actions: endpoint.Slice(stored.Actions), ExpiresAt: endpoint.UTC(stored.ExpiresAt),
			CreatedAt: stored.CreatedAt.UTC(), RevokedAt: endpoint.UTC(stored.RevokedAt), LastUsedAt: endpoint.UTC(stored.LastUsedAt),
		})
	}
	c.JSON(http.StatusOK, answer)
	return nil
}

// RevokeAPIKey handles DELETE /v1/api-keys/:id.
func (h *Handler) RevokeAPIKey(c *gin.Context) error {
	id := c.Param("id")
	if !identity.ValidCredentialID(id) {
		return apierror.InvalidRequest("invalid_api_key_id", "id", "The ID of an API key consists of 16 lowercase letters and digits.")
	}
	who, ctx := middleware.GetAuthContext(c), c.Request.Context()
	if id == who.KeyID {
		return apierror.InvalidRequest("self_revocation_forbidden", "id", "An API key cannot revoke itself.")
	}
	if err := h.deps.Directory.RevokeAPIKeyAudited(ctx, who.ProjectID, id, event(c, "api_key.revoked", "api_key", id, nil)); err != nil {
		return failure(ctx, err)
	}
	c.Status(http.StatusNoContent)
	return nil
}
