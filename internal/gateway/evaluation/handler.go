// Package evaluation serves the control plane of the evaluation modes: projects, keys,
// policies, budgets and tools in the evaluation database. Production has package projects
// instead, and none of these routes.
//
//	handler.go  what all resources have in common
//	projects.go projects and what limits them: policies and budgets
//	keys.go     virtual keys, and the keys of /v1/keys
//	tools.go    tools, toolsets and MCP bindings
package evaluation

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/tooling"
	"github.com/gin-gonic/gin"
)

// Store is the evaluation database.
type Store interface {
	CreateProject(ctx context.Context, project store.Project) error
	ListProjects(ctx context.Context, includeArchived bool) ([]store.Project, error)
	GetProject(ctx context.Context, id string) (*store.Project, error)
	CreatePolicy(ctx context.Context, policy store.Policy) error
	ListPolicies(ctx context.Context, projectID string) ([]store.Policy, error)
	CreateBudget(ctx context.Context, budget store.Budget) error
	ListBudgets(ctx context.Context, projectID string) ([]store.Budget, error)

	CreateVirtualKey(ctx context.Context, key store.VirtualKey) error
	ListVirtualKeys(ctx context.Context, projectID string, includeRevoked bool) ([]store.VirtualKey, error)
	RevokeVirtualKey(ctx context.Context, id string) (projectID string, err error)
	CreateAPIKey(ctx context.Context, key store.APIKey) error
	ListAPIKeys(ctx context.Context, ownerID string, includeRevoked bool) ([]store.APIKey, error)
	RevokeAPIKey(ctx context.Context, id string) error

	CreateToolDefinition(ctx context.Context, tool store.ToolDefinition) error
	ListToolDefinitions(ctx context.Context) ([]store.ToolDefinition, error)
	GetToolDefinition(ctx context.Context, id string) (*store.ToolDefinition, error)
	CreateToolset(ctx context.Context, toolset store.Toolset) error
	ListToolsets(ctx context.Context) ([]store.Toolset, error)
	GetToolset(ctx context.Context, id string) (*store.Toolset, error)
	CreateMCPBinding(ctx context.Context, binding store.MCPBinding) error
	ListMCPBindings(ctx context.Context) ([]store.MCPBinding, error)
}

// Deps is what a Handler needs from the process.
type Deps struct {
	Runtime *gwruntime.Holder
	Store   Store
	Tools   *tooling.Registry
	// The keys that the authentication remembers. They are forgotten after a change.
	APIKeys     *middleware.APIKeyCache
	VirtualKeys *middleware.VirtualKeyCache
	Audit       *store.AsyncAuditLogger // nil if auditing is off
}

// Handler serves the control plane of the evaluation modes.
type Handler struct{ deps Deps }

// New returns a Handler.
func New(deps Deps) *Handler { return &Handler{deps: deps} }

// create stores a new resource of a project, which is empty for one that belongs to none,
// records that, and answers with its document.
func (h *Handler) create(c *gin.Context, project, resource, id string, details map[string]any, document any, save func(ctx context.Context) error) error {
	err := save(c.Request.Context())
	if errors.Is(err, store.ErrConflict) {
		return apierror.NewError(http.StatusConflict, "conflict_error", "resource_conflict", "name", "There is a resource of this kind with the same name already.")
	}
	if err != nil {
		return endpoint.StoreError(c.Request.Context(), err)
	}
	h.audit(c, project, resource+".created", resource, id, details)
	c.JSON(http.StatusOK, document)
	return nil
}

// list answers with the documents of all resources that load returns.
func list[Record, Document any](c *gin.Context, describe func(Record) Document, load func(ctx context.Context) ([]Record, error)) error {
	records, err := load(c.Request.Context())
	if err != nil {
		return endpoint.StoreError(c.Request.Context(), err)
	}
	documents := make([]Document, 0, len(records))
	for _, record := range records {
		documents = append(documents, describe(record))
	}
	c.JSON(http.StatusOK, gin.H{"object": "list", "data": documents})
	return nil
}

func (h *Handler) audit(c *gin.Context, project, kind, resource, id string, details map[string]any) {
	metadata := map[string]any{"request_path": c.FullPath(), "request_method": c.Request.Method}
	maps.Copy(metadata, details)
	event := middleware.AuditEvent(c, kind, resource, id, metadata)
	if project != "" {
		event.ProjectID = project
	}
	h.deps.Audit.Keep(c.Request.Context(), event)
}

// find returns the record that a field of the request refers to.
func find[Record any](ctx context.Context, get func(context.Context, string) (*Record, error), id, resource, field string) (*Record, error) {
	record, err := get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, apierror.InvalidRequest("unknown_"+resource, field, fmt.Sprintf("There is no %s with the ID '%s'.", resource, id))
	}
	if err != nil {
		return nil, endpoint.StoreError(ctx, err)
	}
	return record, nil
}

// now is a time as the database stores it.
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

func missing(field string) error {
	return apierror.InvalidRequest("missing_"+field, field, fmt.Sprintf("Field '%s' is required.", field))
}

func invalid(field, rule string) error {
	return apierror.InvalidRequest("invalid_"+field, field, fmt.Sprintf("Field '%s' %s.", field, rule))
}

// required returns a name or an ID without the white space around it.
func required(field, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", missing(field)
	}
	if !endpoint.Comparable(value) {
		return "", invalid(field, "must be text of at most 256 characters")
	}
	return value, nil
}

const maxDescriptionChars = 4096

func description(value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.ContainsRune(value, 0) || utf8.RuneCountInString(value) > maxDescriptionChars {
		return "", invalid("description", fmt.Sprintf("must be text of at most %d characters", maxDescriptionChars))
	}
	return value, nil
}

// names returns the entries of a list without white space and repetitions. An empty entry
// is refused, because without it a restriction could turn into none.
func names(field string, values []string) ([]string, error) {
	var result []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || !endpoint.Comparable(value) {
			return nil, invalid(field, "must contain only text of 1 to 256 characters")
		}
		if !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	return result, nil
}

// scopes is what a key or a policy permits.
type scopes struct {
	AllowedModels     []string `json:"allowed_models"`
	AllowedModalities []string `json:"allowed_modalities"`
	AllowedToolsets   []string `json:"allowed_toolsets"`
	AllowedMCP        []string `json:"allowed_mcp_bindings"`
}

// normalize checks the lists. Without a list of models, all of them are permitted.
func (s *scopes) normalize() (kinds []modality.Modality, err error) {
	if s.AllowedModels, err = models(s.AllowedModels); err != nil {
		return nil, err
	}
	if s.AllowedToolsets, err = names("allowed_toolsets", s.AllowedToolsets); err != nil {
		return nil, err
	}
	if s.AllowedMCP, err = names("allowed_mcp_bindings", s.AllowedMCP); err != nil {
		return nil, err
	}
	if s.AllowedModalities != nil && len(s.AllowedModalities) == 0 {
		return nil, invalid("allowed_modalities", "must not be empty; leave it out to permit all modalities")
	}
	for _, value := range s.AllowedModalities {
		kind := modality.Modality(value)
		if !kind.Valid() {
			return nil, apierror.InvalidRequest("invalid_allowed_modality", "allowed_modalities", "Field 'allowed_modalities' contains an unsupported modality.")
		}
		if !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds, nil
}

func models(patterns []string) ([]string, error) {
	if patterns == nil {
		return []string{"*"}, nil
	}
	if len(patterns) == 0 {
		return nil, invalid("allowed_models", "must not be empty; leave it out to permit all models")
	}
	return names("allowed_models", patterns)
}

func modalityNames(kinds []modality.Modality) []string {
	var values []string
	for _, kind := range kinds {
		values = append(values, string(kind))
	}
	return values
}
