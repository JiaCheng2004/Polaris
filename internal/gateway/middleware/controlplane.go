package middleware

import (
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
)

// controlPlaneCacheTTL bounds how stale the cached limits of evaluation budgets
// and the policies of a project may be. Administrators change them rarely. What a
// project has spent is never cached.
const controlPlaneCacheTTL = 60 * time.Second

func ControlPlaneAdmin(runtime *gwruntime.Holder) gin.HandlerFunc {
	return httputil.Handle(func(c *gin.Context) error {
		if snapshot := RuntimeSnapshot(c, runtime); snapshot == nil {
			return runtimeUnavailable()
		}
		if !GetAuthContext(c).IsAdmin {
			return apierror.NewError(http.StatusForbidden, "permission_error", "admin_required", "", "Admin access is required for this endpoint.")
		}
		c.Next()
		return nil
	})
}

func ControlPlaneEnabled(runtime *gwruntime.Holder) gin.HandlerFunc {
	return httputil.Handle(func(c *gin.Context) error {
		snapshot := RuntimeSnapshot(c, runtime)
		if snapshot == nil {
			return runtimeUnavailable()
		}
		if !snapshot.Config.ControlPlane.Enabled {
			return apierror.NewError(http.StatusNotFound, "invalid_request_error", "control_plane_disabled", "", "Control-plane management endpoints are disabled.")
		}
		c.Next()
		return nil
	})
}
