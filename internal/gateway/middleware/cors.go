package middleware

import (
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
)

// CORS tells browsers which web pages may use the gateway, and answers their question
// before they send a request.
func CORS(runtime *gwruntime.Holder) gin.HandlerFunc {
	return httputil.Handle(func(c *gin.Context) error {
		cors := corsPolicy(c, runtime)
		if !cors.Enabled {
			c.Next()
			return nil
		}
		origin := c.GetHeader("Origin")
		allowed := allowsOrigin(cors, origin)
		headers := c.Writer.Header()
		headers.Add("Vary", "Origin")
		if allowed {
			if slices.ContainsFunc(cors.AllowedOrigins, isAnyOrigin) {
				origin = "*"
			}
			headers.Set("Access-Control-Allow-Origin", origin)
			if cors.AllowCredentials {
				headers.Set("Access-Control-Allow-Credentials", "true")
			}
		}

		if c.Request.Method != http.MethodOptions {
			if allowed && len(cors.ExposedHeaders) > 0 {
				headers.Set("Access-Control-Expose-Headers", strings.Join(cors.ExposedHeaders, ", "))
			}
			c.Next()
			return nil
		}
		if origin != "" && !allowed {
			return originNotAllowed()
		}
		if allowed {
			headers.Set("Access-Control-Allow-Methods", strings.Join(cors.AllowedMethods, ", "))
			headers.Set("Access-Control-Allow-Headers", strings.Join(cors.AllowedHeaders, ", "))
			if cors.MaxAge > 0 {
				headers.Set("Access-Control-Max-Age", strconv.FormatInt(int64(cors.MaxAge.Seconds()), 10))
			}
		}
		c.AbortWithStatus(http.StatusNoContent)
		return nil
	})
}

// WebSocketOriginAllowed applies the CORS policy to a WebSocket, for which browsers do not
// ask before they connect. Programs outside a browser send no origin.
func WebSocketOriginAllowed(c *gin.Context, runtime *gwruntime.Holder) bool {
	origin := c.GetHeader("Origin")
	return origin == "" || allowsOrigin(corsPolicy(c, runtime), origin)
}

// guardKeyless protects a gateway that asks for no key from the web pages that its users
// visit. A browser sends the requests of any page: for a POST of plain text it does not ask
// before, and that the page cannot read the answer does not make the answer free.
func guardKeyless(request *http.Request, server config.ServerConfig) error {
	if origin := request.Header.Get("Origin"); origin != "" && !allowsOrigin(server.CORS, origin) {
		return originNotAllowed()
	}
	// A page can also let its own name point to this machine (DNS rebinding). To the browser,
	// both are the same site then, and it lets the page read everything.
	host := hostname(request.Host)
	if namesThisMachine(server.Host) && !namesThisMachine(host) && host != "" && net.ParseIP(host) == nil {
		return apierror.NewError(http.StatusForbidden, "permission_error", "host_not_allowed", "",
			"Without authentication, a gateway that listens on a loopback address answers only requests to localhost or to an IP address.")
	}
	return nil
}

func corsPolicy(c *gin.Context, runtime *gwruntime.Holder) config.CORSConfig {
	snapshot := RuntimeSnapshot(c, runtime)
	if snapshot == nil {
		return config.CORSConfig{}
	}
	return snapshot.Config.Server.CORS
}

// allowsOrigin reports whether pages of this origin may use the gateway.
func allowsOrigin(cors config.CORSConfig, origin string) bool {
	return cors.Enabled && origin != "" && slices.ContainsFunc(cors.AllowedOrigins, func(allowed string) bool {
		allowed = strings.TrimSpace(allowed)
		if anyPort, ok := strings.CutSuffix(allowed, ":*"); ok {
			port, matches := strings.CutPrefix(origin, anyPort+":")
			return matches && port != "" && strings.Trim(port, "0123456789") == ""
		}
		return isAnyOrigin(allowed) || allowed == origin
	})
}

func isAnyOrigin(allowed string) bool { return strings.TrimSpace(allowed) == "*" }

func originNotAllowed() error {
	return apierror.NewError(http.StatusForbidden, "permission_error", "cors_origin_not_allowed", "",
		"Web pages of this origin may not use the gateway. Its operator can list the origin in runtime.server.cors.allowed_origins.")
}

func hostname(address string) string {
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	return strings.Trim(address, "[]")
}

func namesThisMachine(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	ip := net.ParseIP(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || ip != nil && ip.IsLoopback()
}
