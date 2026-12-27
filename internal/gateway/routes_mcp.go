package gateway

import (
	"net/http"
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/gateway/broker"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/mcp"
	"github.com/gin-gonic/gin"
)

// registerMCP lays down the MCP endpoints. Production does not have them, because tools and
// bindings do not belong to projects yet.
func registerMCP(engine *gin.Engine, deps Dependencies) {
	tools := broker.New(broker.Deps{
		Runtime: deps.Runtime, Store: deps.Persistence.evaluation, Tools: deps.ToolRegistry, Metrics: deps.Metrics, Version: deps.Version,
	})
	aggregate, binding := httputil.Handle(tools.Aggregate), httputil.Handle(tools.Binding)
	group := engine.Group("/mcp",
		middleware.MCPEnabled(deps.Runtime),
		middleware.MCPOrigin(deps.Runtime),
		authenticateMCP(engine, deps),
		middleware.RateLimit(deps.Runtime, deps.Cache, deps.Logger, deps.Metrics),
		middleware.Budget(deps.Runtime, deps.Persistence.evaluation, deps.Metrics, deps.AuditLogger, deps.Logger, nil),
	)
	group.GET("", aggregate)
	group.POST("", aggregate)
	// These are the methods of the protocol. Others must not reach an upstream server: it
	// could answer TRACE with the credentials that the gateway sent.
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		group.Handle(method, "/:binding_id", binding)
		group.Handle(method, "/:binding_id/*path", binding)
	}
}

// authenticateMCP returns the authentication for MCP: by API key, OAuth or both.
func authenticateMCP(engine *gin.Engine, deps Dependencies) gin.HandlerFunc {
	settings := deps.Config.MCP
	if !slices.Contains(settings.Auth, "oauth") || settings.OAuth.ResourceURI == "" {
		return middleware.Auth(deps.Runtime, deps.Persistence.evaluation, deps.AuthCache, deps.VirtualKeyCache, deps.Logger, nil)
	}
	var apiKeys middleware.Authenticate
	if slices.Contains(settings.Auth, "api_key") {
		apiKeys = middleware.Authenticator(deps.Runtime, deps.Persistence.evaluation, deps.AuthCache, deps.VirtualKeyCache, deps.Logger, nil)
	}
	server := mcp.NewResourceServer(mcp.OAuthConfig{
		ResourceURI:          settings.OAuth.ResourceURI,
		AuthorizationServers: settings.OAuth.AuthorizationServers,
		JWKSCacheTTL:         settings.OAuth.JWKSCacheTTL,
	}, nil)
	metadata := func(c *gin.Context) {
		c.JSON(http.StatusOK, server.ProtectedResourceMetadata(c.Param("binding_id")))
	}
	engine.GET(mcp.MetadataPath, metadata)
	engine.GET(mcp.MetadataPath+"/mcp/:binding_id", metadata)
	return middleware.MCPOAuth(server, apiKeys)
}
