package middleware

import (
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/gin-gonic/gin"
)

// Shed refuses requests above runtime.reliability.shed.global_max_inflight. It
// belongs before authentication and everything else that costs time.
func Shed(manager *reliability.Manager) gin.HandlerFunc {
	return httputil.Handle(func(c *gin.Context) error {
		// Liveness says only that the process can answer. If an overloaded process
		// did not, the orchestrator would restart it and make the overload worse.
		if manager == nil || c.Request.URL.Path == "/health" {
			c.Next()
			return nil
		}
		release, admitted := manager.AdmitGlobal()
		if !admitted {
			return &apierror.APIError{
				Status: http.StatusServiceUnavailable, Type: "overloaded", Code: "server_overloaded",
				Message: "Server is overloaded; please retry shortly.", RetryAfter: time.Second,
			}
		}
		defer release()
		c.Next()
		return nil
	})
}
