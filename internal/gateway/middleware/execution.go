package middleware

import (
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/gin-gonic/gin"
)

// ExecutionScope gives every public request one absolute lifetime and one
// outbound network-attempt budget. Runtime must run first so hot-reloaded
// limits are snapshotted consistently for the request's complete execution.
func ExecutionScope(manager *reliability.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		snapshot, ok := GetRuntimeSnapshot(c)
		if !ok || snapshot == nil {
			c.Next()
			return
		}
		budget := snapshot.Config.Reliability.AttemptBudget
		ctx, cancel := execution.WithScope(
			c.Request.Context(),
			budget.MaxAttempts,
			budget.RequestDeadline,
			budget.StreamIdleTimeout,
		)
		if manager != nil {
			ctx = execution.WithGate(ctx, manager)
		}
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}
