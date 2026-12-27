package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
)

func TestAllowsOrigin(t *testing.T) {
	t.Parallel()
	listed := config.CORSConfig{Enabled: true, AllowedOrigins: []string{" https://console.example ", "http://localhost:*"}}
	everything := config.CORSConfig{Enabled: true, AllowedOrigins: []string{"*"}}
	for _, test := range []struct {
		cors   config.CORSConfig
		origin string
		want   bool
	}{
		{listed, "https://console.example", true},
		{listed, "http://localhost:5173", true},
		{listed, "", false},
		{listed, "null", false},
		{listed, "http://localhost", false},
		{listed, "http://localhost:", false},
		{listed, "http://localhost:5173/path", false},
		{listed, "http://localhost:80@attacker.example", false},
		{listed, "https://attacker.example", false},
		{listed, "https://console.example.attacker.example", false},
		{listed, "https://user@console.example", false},
		{everything, "https://attacker.example", true},
		{everything, "null", true},
		{config.CORSConfig{AllowedOrigins: []string{"*"}}, "https://console.example", false},
	} {
		if got := allowsOrigin(test.cors, test.origin); got != test.want {
			t.Errorf("%v admits %q = %v, want %v", test.cors.AllowedOrigins, test.origin, got, test.want)
		}
	}
}

func TestCORS(t *testing.T) {
	const origin = "https://console.example"
	for name, test := range map[string]struct {
		method, origin string
		adapt          func(*config.CORSConfig)
		status         int
		headers        map[string]string
	}{
		"request of a page": {
			method: http.MethodPost, origin: origin, status: http.StatusOK,
			headers: map[string]string{"Vary": "Origin", "Access-Control-Allow-Origin": origin, "Access-Control-Expose-Headers": "ETag, Retry-After"},
		},
		"request of a page with cookies": {
			method: http.MethodPost, origin: origin, status: http.StatusOK,
			adapt: func(cors *config.CORSConfig) { cors.AllowCredentials, cors.ExposedHeaders = true, nil },
			headers: map[string]string{
				"Vary": "Origin", "Access-Control-Allow-Origin": origin, "Access-Control-Allow-Credentials": "true",
			},
		},
		"request of any page": {
			method: http.MethodGet, origin: "null", status: http.StatusOK,
			adapt:   func(cors *config.CORSConfig) { cors.AllowedOrigins = []string{origin, "*"} },
			headers: map[string]string{"Vary": "Origin", "Access-Control-Allow-Origin": "*", "Access-Control-Expose-Headers": "ETag, Retry-After"},
		},
		"request of a program": {
			method: http.MethodPost, status: http.StatusOK, headers: map[string]string{"Vary": "Origin"},
		},
		"request of another page": {
			method: http.MethodPost, origin: "https://attacker.example", status: http.StatusOK, headers: map[string]string{"Vary": "Origin"},
		},
		"question of a page": {
			method: http.MethodOptions, origin: origin, status: http.StatusNoContent,
			headers: map[string]string{
				"Vary": "Origin", "Access-Control-Allow-Origin": origin, "Access-Control-Allow-Methods": "GET, POST",
				"Access-Control-Allow-Headers": "Authorization, Content-Type", "Access-Control-Max-Age": "3600",
			},
		},
		"question that has to be repeated": {
			method: http.MethodOptions, origin: origin, status: http.StatusNoContent,
			adapt: func(cors *config.CORSConfig) { cors.MaxAge = 0 },
			headers: map[string]string{
				"Vary": "Origin", "Access-Control-Allow-Origin": origin, "Access-Control-Allow-Methods": "GET, POST",
				"Access-Control-Allow-Headers": "Authorization, Content-Type",
			},
		},
		"question of another page": {
			method: http.MethodOptions, origin: "https://attacker.example", status: http.StatusForbidden, headers: map[string]string{"Vary": "Origin"},
		},
		"question of a program": {
			method: http.MethodOptions, status: http.StatusNoContent, headers: map[string]string{"Vary": "Origin"},
		},
		"switched off": {
			method: http.MethodOptions, origin: origin, status: http.StatusOK,
			adapt: func(cors *config.CORSConfig) { cors.Enabled = false }, headers: map[string]string{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Server.CORS = config.CORSConfig{
				Enabled: true, AllowedOrigins: []string{origin}, AllowedMethods: []string{"GET", "POST"},
				AllowedHeaders: []string{"Authorization", "Content-Type"}, ExposedHeaders: []string{"ETag", "Retry-After"}, MaxAge: 3600e9,
			}
			if test.adapt != nil {
				test.adapt(&cfg.Server.CORS)
			}
			engine := gin.New()
			engine.Use(CORS(gwruntime.NewHolder(&cfg, nil)))
			engine.Handle(test.method, "/", func(c *gin.Context) { c.Status(http.StatusOK) })
			request := httptest.NewRequest(test.method, "/", nil)
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Errorf("status = %d, want %d", response.Code, test.status)
			}
			if got := strings.Contains(response.Body.String(), "cors_origin_not_allowed"); got != (test.status == http.StatusForbidden) {
				t.Errorf("body = %s", response.Body)
			}
			for header := range response.Header() {
				if _, wanted := test.headers[header]; !wanted && header != "Content-Type" {
					t.Errorf("unexpected header %s: %s", header, response.Header().Get(header))
				}
			}
			for header, want := range test.headers {
				if got := response.Header().Get(header); got != want {
					t.Errorf("%s = %q, want %q", header, got, want)
				}
			}
		})
	}
}

func TestWebSocketOriginAllowed(t *testing.T) {
	t.Parallel()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "http://gateway.example/v1/realtime/sessions/id/ws", nil)
	if !WebSocketOriginAllowed(c, nil) {
		t.Error("a program was refused")
	}
	c.Request.Header.Set("Origin", "http://gateway.example")
	if WebSocketOriginAllowed(c, nil) {
		t.Error("a page was admitted because the Host header names the same site")
	}
	cfg := config.Default()
	cfg.Server.CORS.AllowedOrigins = []string{"http://gateway.example"}
	if !WebSocketOriginAllowed(c, gwruntime.NewHolder(&cfg, nil)) {
		t.Error("a listed page was refused")
	}
}

// A gateway without keys must not work for the web pages that its users visit.
func TestMCPServesOnlyListedPages(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Server.CORS = config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://console.example.com"}}
	engine := gin.New()
	engine.POST("/mcp", MCPOrigin(gwruntime.NewHolder(&cfg, nil)), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	for origin, want := range map[string]struct {
		status int
		code   string
	}{
		"":                            {http.StatusNoContent, ""},
		"https://console.example.com": {http.StatusNoContent, ""},
		"https://example.com":         {http.StatusForbidden, "mcp_origin_not_allowed"},
		"null":                        {http.StatusForbidden, "mcp_origin_not_allowed"},
	} {
		request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		request.Header.Set("Origin", origin)
		assertErrorCode(t, serve(engine, request), want.status, want.code)
	}
}

func TestKeylessGatewayRefusesForeignPages(t *testing.T) {
	const own = "http://localhost:5173"
	for name, test := range map[string]struct {
		listen, host, origin string
		cors                 bool
		want                 string
	}{
		"program":                              {listen: "127.0.0.1", host: "127.0.0.1:8080", cors: true},
		"program without CORS":                 {listen: "127.0.0.1", host: "localhost:8080"},
		"program that names no host":           {listen: "127.0.0.1", host: "", cors: true},
		"program behind a forwarded port":      {listen: "127.0.0.1", host: "192.0.2.7:8080", cors: true}, // a name cannot point here, so no page can
		"IPv6":                                 {listen: "::1", host: "[::1]:8080", cors: true},
		"IPv6 without a port":                  {listen: "::1", host: "[::1]", cors: true},
		"name for this machine":                {listen: "localhost", host: "Polaris.localhost.:8080", cors: true},
		"listed page":                          {listen: "127.0.0.1", host: "localhost:8080", origin: own, cors: true},
		"listed page without CORS":             {listen: "127.0.0.1", host: "localhost:8080", origin: own, want: "cors_origin_not_allowed"},
		"foreign page":                         {listen: "127.0.0.1", host: "127.0.0.1:8080", origin: "https://attacker.example", cors: true, want: "cors_origin_not_allowed"},
		"foreign page, all addresses":          {listen: "0.0.0.0", host: "gateway.example", origin: "https://attacker.example", cors: true, want: "cors_origin_not_allowed"},
		"sandboxed page":                       {listen: "127.0.0.1", host: "127.0.0.1:8080", origin: "null", cors: true, want: "cors_origin_not_allowed"},
		"page whose name points here":          {listen: "127.0.0.1", host: "attacker.example:8080", cors: true, want: "host_not_allowed"},
		"page whose name looks like localhost": {listen: "::1", host: "localhost.attacker.example", cors: true, want: "host_not_allowed"},
		"program in the network":               {listen: "0.0.0.0", host: "gateway.example", cors: true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Server.Host, cfg.Server.CORS.Enabled = test.listen, test.cors
			engine := gin.New()
			engine.POST("/", Auth(gwruntime.NewHolder(&cfg, nil), nil, nil, nil, nil, nil), func(c *gin.Context) { c.Status(http.StatusOK) })
			request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
			request.Host = test.host
			request.Header.Set("Content-Type", "text/plain") // for which browsers do not ask
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			if test.want == "" && response.Code != http.StatusOK ||
				test.want != "" && (response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), test.want)) {
				t.Errorf("%d %s, want %q", response.Code, response.Body, test.want)
			}
		})
	}
}
