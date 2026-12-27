package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
)

// EvaluationBudgetStore serves the approximate budgets of the evaluation modes.
type EvaluationBudgetStore interface {
	ListBudgets(context.Context, string) ([]store.Budget, error)
	GetUsage(context.Context, store.UsageFilter) (store.UsageReport, error)
}

type evaluationBudgets struct {
	store    EvaluationBudgetStore
	limits   *store.TTLCache[[]store.Budget]
	recorder *metrics.Recorder
	audit    *store.AsyncAuditLogger
	logger   *slog.Logger
}

// check returns an error if the project of the caller has reached the limit of
// one of its budgets, or if nobody can tell.
func (b *evaluationBudgets) check(c *gin.Context) error {
	auth := GetAuthContext(c)
	if auth.ProjectID == "" {
		return nil
	}
	if b.store == nil {
		return budgetUnavailableError()
	}
	ctx, span := obs.StartInternalSpan(c.Request.Context(), "budget.evaluate", attribute.String("polaris.project_id", auth.ProjectID))
	defer span.End()

	budgets, err := b.limits.Load(auth.ProjectID, func() ([]store.Budget, error) { return b.store.ListBudgets(ctx, auth.ProjectID) })
	if err != nil {
		b.logger.Error("budget lookup failed", "project_id", auth.ProjectID, "error", err)
		return budgetUnavailableError()
	}
	for _, budget := range budgets {
		if budget.Mode != store.BudgetModeHard {
			continue
		}
		spent := budgetWindow(time.Now().UTC(), budget.Window)
		spent.ProjectID = auth.ProjectID
		usage, err := b.store.GetUsage(ctx, spent)
		if err != nil {
			b.logger.Error("budget usage lookup failed", "project_id", auth.ProjectID, "budget_id", budget.ID, "error", err)
			return budgetUnavailableError()
		}
		if budget.LimitUSD > 0 && usage.TotalCost >= budget.LimitUSD || budget.LimitRequests > 0 && usage.TotalRequests >= budget.LimitRequests {
			span.SetAttributes(attribute.String("polaris.budget_id", budget.ID), attribute.Bool("polaris.budget.denied", true))
			b.reportDenial(c, budget, usage)
			return apierror.NewError(http.StatusTooManyRequests, "budget_exceeded", "budget_exceeded", "", "Project hard budget has been exceeded.")
		}
	}
	return nil
}

func (b *evaluationBudgets) reportDenial(c *gin.Context, budget store.Budget, usage store.UsageReport) {
	operation, _ := admissionOperation(c)
	b.recorder.IncBudgetDenial(operation)
	if b.audit == nil {
		return
	}
	b.audit.Log(AuditEvent(c, "budget.denied", "budget", budget.ID, map[string]any{
		"budget_id":      budget.ID,
		"budget_name":    budget.Name,
		"limit_usd":      budget.LimitUSD,
		"limit_requests": budget.LimitRequests,
		"window":         budget.Window,
		"total_cost_usd": usage.TotalCost,
		"total_requests": usage.TotalRequests,
		"request_path":   c.FullPath(),
		"request_method": c.Request.Method,
	}))
}

// budgetWindow returns a filter for the current window. It ends a second from
// now, so that requests logged in this moment count.
func budgetWindow(now time.Time, window string) store.UsageFilter {
	day := 1
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "lifetime":
		return store.UsageFilter{}
	case "daily":
		day = now.Day()
	}
	from, to := time.Date(now.Year(), now.Month(), day, 0, 0, 0, 0, now.Location()), now.Add(time.Second)
	return store.UsageFilter{From: &from, To: &to}
}
