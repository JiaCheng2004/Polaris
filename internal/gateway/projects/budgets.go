package projects

import (
	"net/http"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/gin-gonic/gin"
)

// policy is a hard budget as callers see it. Amounts are texts, because not every client
// can represent all 64-bit integers as numbers.
type policy struct {
	ID             string            `json:"id"`
	OrganizationID string            `json:"organization_id"`
	ProjectID      string            `json:"project_id"`
	Name           string            `json:"name"`
	LimitNanos     int64             `json:"limit_nanos,string"`
	Currency       string            `json:"currency"`
	Window         budget.WindowKind `json:"window"`
	Version        int64             `json:"version"`
	CreatedAt      time.Time         `json:"created_at"`
	Usage          *usage            `json:"usage,omitempty"`
}

// usage says what of a budget is gone in its current window.
type usage struct {
	WindowStart    time.Time `json:"window_start"`
	WindowEnd      time.Time `json:"window_end"`
	SpentNanos     int64     `json:"spent_nanos,string"`
	ReservedNanos  int64     `json:"reserved_nanos,string"`
	RemainingNanos int64     `json:"remaining_nanos,string"`
}

func describePolicy(stored budget.Policy) policy {
	return policy{
		ID: stored.ID, OrganizationID: stored.OrganizationID, ProjectID: stored.ProjectID, Name: stored.Name,
		LimitNanos: stored.LimitNanos, Currency: "USD", Window: stored.WindowKind, Version: stored.Version, CreatedAt: stored.CreatedAt.UTC(),
	}
}

// terms are what a request says about a budget.
type terms struct {
	Name       string            `json:"name"`
	LimitNanos string            `json:"limit_nanos"`
	Window     budget.WindowKind `json:"window"`
}

// policy returns the budget with this ID that the terms describe.
func (t terms) policy(c *gin.Context, id string) (budget.Policy, error) {
	budgetName, err := name("name", t.Name)
	if err != nil {
		return budget.Policy{}, err
	}
	limit, err := strconv.ParseInt(t.LimitNanos, 10, 64)
	if err != nil || limit <= 0 || strconv.FormatInt(limit, 10) != t.LimitNanos {
		return budget.Policy{}, apierror.InvalidRequest("invalid_limit_nanos", "limit_nanos", "Field 'limit_nanos' must be a positive number of nano-USD, written as a string of digits.")
	}
	if !t.Window.Valid() {
		return budget.Policy{}, apierror.InvalidRequest("invalid_window", "window", "Field 'window' must be 'daily', 'monthly', or 'lifetime'.")
	}
	who := middleware.GetAuthContext(c)
	return budget.Policy{
		ID: id, OrganizationID: who.OrganizationID, ProjectID: who.ProjectID, Name: budgetName,
		LimitNanos: limit, WindowKind: t.Window, Version: 1, CreatedAt: now(),
	}, nil
}

// CreateBudget handles POST /v1/budgets.
func (h *Handler) CreateBudget(c *gin.Context) error {
	var request terms
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	wanted, err := request.policy(c, uuid.New().String())
	if err != nil {
		return err
	}
	change := event(c, "hard_budget.created", "hard_budget", wanted.ID, map[string]any{
		"name": wanted.Name, "limit_nanos": request.LimitNanos, "window": wanted.WindowKind, "version": wanted.Version,
	})
	return created(c, describePolicy(wanted), false, func(completion durableidempotency.Completion) error {
		return h.deps.Budgets.CreatePolicyIdempotent(c.Request.Context(), wanted, change, completion)
	})
}

// ListBudgets handles GET /v1/budgets, which also tells what is left of each budget.
func (h *Handler) ListBudgets(c *gin.Context) error {
	who, ctx := middleware.GetAuthContext(c), c.Request.Context()
	found, err := h.deps.Budgets.ListPolicyUsage(ctx, who.OrganizationID, who.ProjectID, time.Now())
	if err != nil {
		return failure(ctx, err)
	}
	data := []policy{}
	for _, stored := range found {
		described := describePolicy(stored.Policy)
		described.Usage = &usage{
			WindowStart: stored.WindowStart.UTC(), WindowEnd: stored.WindowEnd.UTC(),
			SpentNanos: stored.SpentNanos, ReservedNanos: stored.ReservedNanos, RemainingNanos: stored.RemainingNanos,
		}
		data = append(data, described)
	}
	c.JSON(http.StatusOK, struct {
		Object string   `json:"object"`
		Data   []policy `json:"data"`
	}{"list", data})
	return nil
}

// UpdateBudget handles PATCH /v1/budgets/:id. What the project has spent counts against
// the new limit.
func (h *Handler) UpdateBudget(c *gin.Context) error {
	id, err := budgetID(c)
	if err != nil {
		return err
	}
	var request struct {
		terms
		ExpectedVersion int64 `json:"expected_version"`
	}
	if err := endpoint.DecodeJSON(c, &request); err != nil {
		return err
	}
	wanted, err := request.policy(c, id)
	if err != nil {
		return err
	}
	if request.ExpectedVersion < 1 {
		return apierror.InvalidRequest("invalid_version", "expected_version", "Field 'expected_version' must be the version of the budget that the request changes.")
	}
	ctx := c.Request.Context()
	updated, err := h.deps.Budgets.UpdatePolicyAudited(ctx, wanted, request.ExpectedVersion, event(c, "hard_budget.updated", "hard_budget", id, map[string]any{
		"name": wanted.Name, "limit_nanos": request.LimitNanos, "window": wanted.WindowKind, "expected_version": request.ExpectedVersion,
	}))
	if err != nil {
		return failure(ctx, err)
	}
	c.JSON(http.StatusOK, describePolicy(updated))
	return nil
}

// ArchiveBudget handles DELETE /v1/budgets/:id. Requests that have a reservation are
// still charged to the budget.
func (h *Handler) ArchiveBudget(c *gin.Context) error {
	id, err := budgetID(c)
	if err != nil {
		return err
	}
	version, err := strconv.ParseInt(strings.TrimSpace(c.Query("expected_version")), 10, 64)
	if err != nil || version < 1 {
		return apierror.InvalidRequest("invalid_version", "expected_version", "Query parameter 'expected_version' must be the version of the budget that the request archives.")
	}
	who, ctx := middleware.GetAuthContext(c), c.Request.Context()
	if err := h.deps.Budgets.ArchivePolicyAudited(ctx, who.OrganizationID, who.ProjectID, id, version,
		event(c, "hard_budget.archived", "hard_budget", id, map[string]any{"expected_version": version})); err != nil {
		return failure(ctx, err)
	}
	c.Status(http.StatusNoContent)
	return nil
}

func budgetID(c *gin.Context) (string, error) {
	id, ok := canonicalUUID(c.Param("id"))
	if !ok {
		return "", apierror.InvalidRequest("invalid_budget_id", "id", "The ID of a budget must be a UUID.")
	}
	return id, nil
}
