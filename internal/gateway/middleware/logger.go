package middleware

import (
	"cmp"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/gin-gonic/gin"
)

// Logger writes one line for every request, also for one that ends by aborting
// the connection.
func Logger(logger *slog.Logger) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}

	return func(c *gin.Context) {
		start := time.Now()
		aborted := true
		defer func() {
			auth := GetAuthContext(c)
			outcome, _ := GetRequestOutcome(c)
			level, errorType, failure := describeFailure(c)
			attributes := append([]any{
				"request_id", GetRequestID(c),
				"trace_id", GetTraceID(c),
				"method", c.Request.Method,
				"path", c.FullPath(),
				"status", answeredStatus(c, outcome),
				"latency_ms", time.Since(start).Milliseconds(),
				"project_id", auth.ProjectID,
				"key_id", auth.KeyID,
				"key_prefix", auth.KeyPrefix,
				"auth_source", auth.TokenSource,
				"model", outcome.Model,
				"provider", outcome.Provider,
				"modality", outcome.Modality,
				"interface_family", cmp.Or(outcome.InterfaceFamily, interfaceFamilyFromPath(c.FullPath())),
				"token_source", usageTokenSource(outcome),
				"cache_status", cmp.Or(outcome.CacheStatus, c.Writer.Header().Get("X-Polaris-Cache")),
				"fallback_model", cmp.Or(outcome.FallbackModel, c.Writer.Header().Get("X-Polaris-Fallback")),
				"toolset", outcome.Toolset,
				"mcp_binding", outcome.MCPBinding,
				"tokens", outcome.TotalTokens,
				"error_type", cmp.Or(outcome.ErrorType, errorType),
			}, failure...)
			if aborted {
				attributes = append(attributes, "aborted", true)
			}
			logger.Log(c.Request.Context(), level, "http request", attributes...)
		}()
		c.Next()
		aborted = false
	}
}

// describeFailure tells operators what the response does not reveal.
func describeFailure(c *gin.Context) (level slog.Level, errorType string, attributes []any) {
	last := c.Errors.Last()
	if last == nil {
		return slog.LevelInfo, "", nil
	}
	var apiErr *apierror.APIError
	if !errors.As(last.Err, &apiErr) {
		return slog.LevelError, "internal_error", []any{"error", last.Err}
	}
	attributes = []any{"error_code", apiErr.Code}
	if apiErr.Upstream != "" {
		attributes = append(attributes, "upstream", apiErr.Upstream)
	}
	if apiErr.Status >= http.StatusInternalServerError {
		return slog.LevelWarn, apiErr.Type, attributes
	}
	return slog.LevelInfo, apiErr.Type, attributes
}
