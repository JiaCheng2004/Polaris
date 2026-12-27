package uploads

import (
	"context"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

// Evaluation keeps what only the evaluation modes have: projects that exist because
// somebody uses them, and budgets for the space of files.
type Evaluation interface {
	store.EvaluationProjects
	ListBudgets(ctx context.Context, projectID string) ([]store.Budget, error)
	SumProjectFileBytes(ctx context.Context, projectID string) (int64, error)
	CountProjectFiles(ctx context.Context, projectID string) (int64, error)
}

// ensureProject creates the project that a file belongs to if it does not exist.
func (h *Handler) ensureProject(ctx context.Context, project string) error {
	if h.deps.Evaluation == nil {
		return unavailable("evaluation_store_unavailable", "Evaluation storage for files is unavailable.")
	}
	if err := store.EnsureProject(ctx, h.deps.Evaluation, project, "Compatibility project created for file storage."); err != nil {
		return endpoint.StoreError(ctx, err)
	}
	return nil
}

// checkBudgets refuses a file for which a budget of the project has no room, or warns
// about it in the audit log if the budget is a soft one.
func (h *Handler) checkBudgets(ctx context.Context, c *gin.Context, who *caller, file *store.File) error {
	budgets, err := h.deps.Evaluation.ListBudgets(ctx, file.ProjectID)
	if err != nil {
		return endpoint.StoreError(ctx, err)
	}
	for _, budget := range budgets {
		over, usage, err := h.exceeds(ctx, budget, file)
		if err != nil {
			return endpoint.StoreError(ctx, err)
		}
		switch {
		case !over:
		case budget.Mode == store.BudgetModeHard:
			h.audit(c, "file.quota_denied", file, usage)
			return apierror.NewError(http.StatusTooManyRequests, "budget_exceeded", "budget_exceeded", "", "Project file storage budget has been exceeded.")
		default:
			h.audit(c, "file.quota_warning", file, usage)
		}
	}
	return nil
}

func (h *Handler) exceeds(ctx context.Context, budget store.Budget, file *store.File) (over bool, usage map[string]any, err error) {
	usage = map[string]any{
		"budget_id": budget.ID, "budget_name": budget.Name, "mode": budget.Mode,
		"limit_file_bytes": budget.LimitFileBytes, "limit_file_count": budget.LimitFileCount,
	}
	if budget.LimitFileBytes > 0 {
		current, err := h.deps.Evaluation.SumProjectFileBytes(ctx, file.ProjectID)
		if err != nil {
			return false, nil, err
		}
		usage["current_file_bytes"], usage["next_file_bytes"] = current, current+file.Size
		over = current+file.Size > budget.LimitFileBytes
	}
	if budget.LimitFileCount > 0 {
		current, err := h.deps.Evaluation.CountProjectFiles(ctx, file.ProjectID)
		if err != nil {
			return false, nil, err
		}
		usage["current_file_count"], usage["next_file_count"] = current, current+1
		over = over || current+1 > budget.LimitFileCount
	}
	return over, usage, nil
}
