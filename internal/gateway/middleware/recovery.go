package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/gin-gonic/gin"
)

// Recovery answers a request whose handler panicked. Middleware that reports on
// requests has to be registered before it to see the answer.
func Recovery(logger *slog.Logger) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}

	return func(c *gin.Context) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if recovered == http.ErrAbortHandler {
				httputil.AbortCommittedResponse()
			}
			logger.Error("panic recovered", "request_id", GetRequestID(c), "panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
			if c.Writer.Written() {
				// An error after part of a response would pass for its content.
				httputil.AbortCommittedResponse()
			}
			httputil.WriteError(c, apierror.From(nil))
		}()
		c.Next()
	}
}
