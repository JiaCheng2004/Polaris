package middleware

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/mcp"
	"github.com/gin-gonic/gin"
)

// MCPOAuth authenticates callers of the MCP endpoints with OAuth access tokens (RFC 9728).
// Credentials that do not look like a JWT go to other, which may be nil. A refusal carries a
// challenge (RFC 6750), from which clients learn where to get a token and for which scope.
func MCPOAuth(server *mcp.ResourceServer, other Authenticate) gin.HandlerFunc {
	return httputil.Handle(func(c *gin.Context) error {
		binding := c.Param("binding_id")
		auth, err := authenticateOAuth(c, server, binding, other)
		if refusal := new(apierror.APIError); errors.As(err, &refusal) {
			challenge := fmt.Sprintf(`resource_metadata="%s", scope="%s"`, server.MetadataURL(binding), mcp.ScopeAll)
			switch {
			case refusal.Status == http.StatusUnauthorized:
				c.Header("WWW-Authenticate", "Bearer "+challenge)
			case refusal.Code == "insufficient_scope":
				c.Header("WWW-Authenticate", `Bearer error="insufficient_scope", `+challenge)
			}
		}
		if err != nil {
			return err
		}
		SetAuthContext(c, auth)
		c.Next()
		return nil
	})
}

func authenticateOAuth(c *gin.Context, server *mcp.ResourceServer, binding string, other Authenticate) (AuthContext, error) {
	token, err := bearerToken(c)
	if isJWT := err == nil && strings.Count(token, ".") == 2; !isJWT {
		if other == nil {
			return AuthContext{}, unauthenticated("missing_token", "MCP requires an OAuth bearer token.")
		}
		return other(c)
	}
	claims, err := server.ValidateToken(c.Request.Context(), token, binding)
	if err != nil {
		return AuthContext{}, unauthenticated("invalid_token", "OAuth token validation failed.")
	}
	auth := authContextFromClaims(claims)
	if len(auth.AllowedMCPBindings) == 0 {
		return AuthContext{}, apierror.NewError(http.StatusForbidden, "permission_error", "insufficient_scope", "",
			"The access token has no scope for MCP. The scope mcp permits every tool.")
	}
	return auth, nil
}

// authContextFromClaims translates the scopes of a token. The scope mcp, or mcp:*, permits
// everything, mcp:binding:<id> one binding and mcp:toolset:<id> one toolset.
func authContextFromClaims(claims mcp.Claims) AuthContext {
	auth := AuthContext{Mode: "oauth", TokenSource: "oauth", OwnerID: claims.Subject, KeyID: "oauth:" + claims.Issuer + "#" + claims.Subject}
	for _, scope := range claims.Scopes {
		if scope == mcp.ScopeAll || scope == mcp.ScopeAll+":*" {
			auth.AllowedMCPBindings, auth.AllowedToolsets = everything(), everything()
			break
		}
		if id, found := strings.CutPrefix(scope, "mcp:binding:"); found {
			auth.AllowedMCPBindings = append(auth.AllowedMCPBindings, id)
		}
		if id, found := strings.CutPrefix(scope, "mcp:toolset:"); found {
			auth.AllowedToolsets = append(auth.AllowedToolsets, id)
		}
	}
	return auth
}
