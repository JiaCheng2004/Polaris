package evaluation

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

type projectDocument struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
}

func describeProject(project store.Project) projectDocument {
	return projectDocument{
		ID: project.ID, Name: project.Name, Description: project.Description,
		CreatedAt: project.CreatedAt.UTC(), ArchivedAt: endpoint.UTC(project.ArchivedAt),
	}
}

// CreateProject handles POST /v1/projects.
func (h *Handler) CreateProject(c *gin.Context) error {
	var request struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	name, err := required("name", request.Name)
	if err != nil {
		return err
	}
	about, err := description(request.Description)
	if err != nil {
		return err
	}
	project := store.Project{ID: "proj_" + store.NewID(), Name: name, Description: about, CreatedAt: now()}
	return h.create(c, project.ID, "project", project.ID, map[string]any{"name": name}, describeProject(project),
		func(ctx context.Context) error { return h.deps.Store.CreateProject(ctx, project) })
}

// ListProjects handles GET /v1/projects.
func (h *Handler) ListProjects(c *gin.Context) error {
	archived, err := endpoint.QueryBool(c, "include_archived")
	if err != nil {
		return err
	}
	return list(c, describeProject, func(ctx context.Context) ([]store.Project, error) {
		return h.deps.Store.ListProjects(ctx, archived)
	})
}

// member returns the name of a new resource and the project it belongs to, which must
// exist.
func (h *Handler) member(ctx context.Context, project, name string) (string, string, error) {
	project, err := required("project_id", project)
	if err != nil {
		return "", "", err
	}
	if name, err = required("name", name); err != nil {
		return "", "", err
	}
	_, err = find(ctx, h.deps.Store.GetProject, project, "project", "project_id")
	return project, name, err
}

type policyDocument struct {
	ID                string    `json:"id"`
	ProjectID         string    `json:"project_id"`
	Name              string    `json:"name"`
	Description       string    `json:"description,omitempty"`
	AllowedModels     []string  `json:"allowed_models"`
	AllowedModalities []string  `json:"allowed_modalities,omitempty"`
	AllowedToolsets   []string  `json:"allowed_toolsets,omitempty"`
	AllowedMCP        []string  `json:"allowed_mcp_bindings,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
}

func describePolicy(policy store.Policy) policyDocument {
	return policyDocument{
		ID: policy.ID, ProjectID: policy.ProjectID, Name: policy.Name, Description: policy.Description,
		AllowedModels: endpoint.Slice(policy.AllowedModels), AllowedModalities: modalityNames(policy.AllowedModalities),
		AllowedToolsets: policy.AllowedToolsets, AllowedMCP: policy.AllowedMCP, CreatedAt: policy.CreatedAt.UTC(),
	}
}

// CreatePolicy handles POST /v1/policies.
func (h *Handler) CreatePolicy(c *gin.Context) error {
	var request struct {
		ProjectID   string `json:"project_id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		scopes
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	kinds, err := request.normalize()
	if err != nil {
		return err
	}
	about, err := description(request.Description)
	if err != nil {
		return err
	}
	project, name, err := h.member(c.Request.Context(), request.ProjectID, request.Name)
	if err != nil {
		return err
	}
	policy := store.Policy{
		ID: "pol_" + store.NewID(), ProjectID: project, Name: name, Description: about,
		AllowedModels: request.AllowedModels, AllowedModalities: kinds,
		AllowedToolsets: request.AllowedToolsets, AllowedMCP: request.AllowedMCP, CreatedAt: now(),
	}
	return h.create(c, project, "policy", policy.ID, map[string]any{"name": name}, describePolicy(policy),
		func(ctx context.Context) error { return h.deps.Store.CreatePolicy(ctx, policy) })
}

// ListPolicies handles GET /v1/policies.
func (h *Handler) ListPolicies(c *gin.Context) error {
	project, err := endpoint.QueryText(c, "project_id")
	if err != nil {
		return err
	}
	return list(c, describePolicy, func(ctx context.Context) ([]store.Policy, error) {
		return h.deps.Store.ListPolicies(ctx, project)
	})
}

type budgetDocument struct {
	ID             string           `json:"id"`
	ProjectID      string           `json:"project_id"`
	Name           string           `json:"name"`
	Mode           store.BudgetMode `json:"mode"`
	LimitUSD       float64          `json:"limit_usd"`
	LimitRequests  int64            `json:"limit_requests"`
	LimitFileBytes int64            `json:"limit_file_bytes"`
	LimitFileCount int64            `json:"limit_file_count"`
	Window         string           `json:"window"`
	CreatedAt      time.Time        `json:"created_at"`
}

func describeBudget(budget store.Budget) budgetDocument {
	return budgetDocument{
		ID: budget.ID, ProjectID: budget.ProjectID, Name: budget.Name, Mode: budget.Mode,
		LimitUSD: budget.LimitUSD, LimitRequests: budget.LimitRequests,
		LimitFileBytes: budget.LimitFileBytes, LimitFileCount: budget.LimitFileCount,
		Window: budget.Window, CreatedAt: budget.CreatedAt.UTC(),
	}
}

// CreateBudget handles POST /v1/budgets.
func (h *Handler) CreateBudget(c *gin.Context) error {
	var request struct {
		ProjectID      string  `json:"project_id"`
		Name           string  `json:"name"`
		Mode           string  `json:"mode"`
		LimitUSD       float64 `json:"limit_usd"`
		LimitRequests  int64   `json:"limit_requests"`
		LimitFileBytes int64   `json:"limit_file_bytes"`
		LimitFileCount int64   `json:"limit_file_count"`
		Window         string  `json:"window"`
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	budget := store.Budget{
		ID: "bud_" + store.NewID(), Mode: store.BudgetMode(request.Mode),
		LimitUSD: request.LimitUSD, LimitRequests: request.LimitRequests,
		LimitFileBytes: request.LimitFileBytes, LimitFileCount: request.LimitFileCount,
		Window: cmp.Or(request.Window, "monthly"), CreatedAt: now(),
	}
	if !budget.Mode.Valid() {
		return invalid("mode", "must be soft or hard")
	}
	if !slices.Contains([]string{"daily", "monthly", "lifetime"}, budget.Window) {
		return invalid("window", "must be daily, monthly or lifetime")
	}
	if min(budget.LimitUSD, float64(budget.LimitRequests), float64(budget.LimitFileBytes), float64(budget.LimitFileCount)) < 0 {
		return apierror.InvalidRequest("invalid_limit", "", "The limits of a budget must not be negative.")
	}
	if budget.LimitUSD == 0 && budget.LimitRequests == 0 && budget.LimitFileBytes == 0 && budget.LimitFileCount == 0 {
		return apierror.InvalidRequest("missing_limit", "", "A budget needs a limit above 0. A limit of 0 is none.")
	}
	var err error
	if budget.ProjectID, budget.Name, err = h.member(c.Request.Context(), request.ProjectID, request.Name); err != nil {
		return err
	}
	return h.create(c, budget.ProjectID, "budget", budget.ID, map[string]any{"name": budget.Name, "mode": budget.Mode}, describeBudget(budget),
		func(ctx context.Context) error { return h.deps.Store.CreateBudget(ctx, budget) })
}

// ListBudgets handles GET /v1/budgets.
func (h *Handler) ListBudgets(c *gin.Context) error {
	project, err := endpoint.QueryText(c, "project_id")
	if err != nil {
		return err
	}
	return list(c, describeBudget, func(ctx context.Context) ([]store.Budget, error) {
		return h.deps.Store.ListBudgets(ctx, project)
	})
}
