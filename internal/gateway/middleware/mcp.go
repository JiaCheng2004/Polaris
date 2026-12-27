package middleware

import (
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
)

func MCPEnabled(runtime *gwruntime.Holder) gin.HandlerFunc {
	return httputil.Handle(func(c *gin.Context) error {
		snapshot := RuntimeSnapshot(c, runtime)
		if snapshot == nil {
			return runtimeUnavailable()
		}
		if !snapshot.Config.MCP.Enabled {
			return apierror.NewError(http.StatusNotFound, "invalid_request_error", "mcp_disabled", "", "MCP broker endpoints are disabled.")
		}
		c.Next()
		return nil
	})
}

// MCPOrigin refuses requests of web pages that the CORS policy does not list. The
// Streamable HTTP transport requires it against DNS rebinding; leaving out the
// CORS headers would keep a page from reading the answer, not from calling a tool.
func MCPOrigin(runtime *gwruntime.Holder) gin.HandlerFunc {
	return httputil.Handle(func(c *gin.Context) error {
		if origin := c.GetHeader("Origin"); origin != "" && !allowsOrigin(corsPolicy(c, runtime), origin) {
			return apierror.NewError(http.StatusForbidden, "permission_error", "mcp_origin_not_allowed", "", "MCP request origin is not allowed.")
		}
		c.Next()
		return nil
	})
}
