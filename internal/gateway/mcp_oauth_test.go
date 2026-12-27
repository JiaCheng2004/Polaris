package gateway

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/tooling"
	"github.com/golang-jwt/jwt/v5"
)

// issuer is an authorization server that signs the tokens of a test.
type issuer struct {
	*httptest.Server
	key *ecdsa.PrivateKey
}

func newIssuer(t *testing.T) *issuer {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	server := &issuer{key: key}
	server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		documents := map[string]any{
			"/.well-known/oauth-authorization-server": map[string]any{"issuer": server.URL, "jwks_uri": server.URL + "/keys"},
			"/keys": map[string]any{"keys": []any{map[string]any{
				"kty": "EC", "crv": "P-256", "kid": "one",
				"x": base64.RawURLEncoding.EncodeToString(point[1:33]), "y": base64.RawURLEncoding.EncodeToString(point[33:]),
			}}},
		}
		if documents[r.URL.Path] == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(documents[r.URL.Path])
	}))
	t.Cleanup(server.Close)
	return server
}

func (i *issuer) token(t *testing.T, audience, scope string) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": i.URL, "aud": audience, "sub": "ada", "exp": time.Now().Add(time.Hour).Unix(), "scope": scope,
	})
	token.Header["kid"] = "one"
	signed, err := token.SignedString(i.key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func TestMCPWithOAuth(t *testing.T) {
	const (
		resource  = "https://gateway.example/mcp"
		challenge = `Bearer resource_metadata="https://gateway.example/.well-known/oauth-protected-resource", scope="mcp"`
		admin     = "bootstrap-secret"
	)
	issuer := newIssuer(t)
	for _, methods := range [][]string{{"oauth"}, {"api_key", "oauth"}} {
		cfg := testConfig(t)
		cfg.Auth.Mode = config.AuthModeVirtualKeys
		cfg.Auth.BootstrapAdminKeyHash = middleware.HashAPIKey(admin)
		cfg.ControlPlane.Enabled, cfg.Tools.Enabled, cfg.MCP.Enabled = true, true, true
		cfg.MCP.Auth = methods
		cfg.MCP.OAuth = config.MCPOAuthConfig{ResourceURI: resource, AuthorizationServers: []string{issuer.URL}}
		engine := newGateway(t, Dependencies{Config: cfg, ToolRegistry: tooling.NewRegistry()})

		toolset := createToolsetViaControlPlane(t, engine, admin, createToolViaControlPlane(t, engine, admin))
		binding := createBindingViaControlPlane(t, engine, admin, toolset)
		project := createProjectViaControlPlane(t, engine, admin, "Acme")
		key := createVirtualKeyViaControlPlane(t, engine, admin, project, []string{toolset}, []string{binding})

		for path, address := range map[string]string{"": resource, "/mcp/" + binding: resource + "/" + binding} {
			metadata := httptest.NewRecorder()
			engine.ServeHTTP(metadata, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource"+path, nil))
			var got map[string]any
			if err := json.Unmarshal(metadata.Body.Bytes(), &got); err != nil || !reflect.DeepEqual(got, map[string]any{
				"resource": address, "authorization_servers": []any{issuer.URL}, "scopes_supported": []any{"mcp"}, "bearer_methods_supported": []any{"header"},
			}) {
				t.Errorf("metadata = %s", metadata.Body)
			}
		}

		type want struct {
			path, credential string
			status           int
			answer           string // a part of it
			challenge        string
		}
		everything := issuer.token(t, resource, "openid mcp")
		noScope := `Bearer error="insufficient_scope", ` + strings.TrimPrefix(challenge, "Bearer ")
		tests := map[string]want{
			"every tool":           {"/mcp", everything, 200, `"name":"` + binding + `_Echo"`, ""},
			"every binding":        {"/mcp/" + binding, issuer.token(t, resource, "mcp:*"), 200, `"name":"Echo"`, ""},
			"one binding":          {"/mcp/" + binding, issuer.token(t, resource, "mcp:binding:"+binding+" mcp:toolset:"+toolset), 200, `"name":"Echo"`, ""},
			"another binding":      {"/mcp/" + binding, issuer.token(t, resource, "mcp:binding:other"), 403, "mcp_binding_not_allowed", ""},
			"not its toolset":      {"/mcp/" + binding, issuer.token(t, resource, "mcp:binding:"+binding), 403, "toolset_not_allowed", ""},
			"for one binding":      {"/mcp/" + binding, issuer.token(t, resource+"/"+binding, "mcp"), 200, `"name":"Echo"`, ""},
			"for this binding":     {"/mcp", issuer.token(t, resource+"/"+binding, "mcp"), 401, "invalid_token", challenge},
			"for another binding":  {"/mcp/" + binding, issuer.token(t, resource+"/other", "mcp"), 401, "invalid_token", strings.Replace(challenge, `resource"`, `resource/mcp/`+binding+`"`, 1)},
			"no scope for MCP":     {"/mcp", issuer.token(t, resource, "openid mcp:toolset:"+toolset), 403, "insufficient_scope", noScope},
			"for another resource": {"/mcp", issuer.token(t, "https://other.example/mcp", "mcp"), 401, "invalid_token", challenge},
			"a changed token":      {"/mcp", everything[:len(everything)-10] + "AAAAAAAAAA", 401, "invalid_token", challenge},
			"no credentials":       {"/mcp", "", 401, "missing_token", challenge},
			"an API key":           {"/mcp", key, 401, "missing_token", challenge},
			"outside of MCP":       {"/v1/embeddings", everything, 401, "invalid_api_key", ""},
		}
		if slices.Contains(methods, "api_key") {
			tests["no credentials"] = want{"/mcp", "", 401, "missing_api_key", challenge}
			tests["an API key"] = want{"/mcp", key, 200, `"name":"` + binding + `_Echo"`, ""}
			tests["a wrong API key"] = want{"/mcp", key + "x", 401, "invalid_api_key", challenge}
		}
		for name, test := range tests {
			request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			request.Header.Set("Content-Type", "application/json")
			if test.credential != "" {
				request.Header.Set("Authorization", "Bearer "+test.credential)
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			if got := response.Header().Get("WWW-Authenticate"); response.Code != test.status || got != test.challenge || !strings.Contains(response.Body.String(), test.answer) {
				t.Errorf("%v, %s: %d %q\n%s", methods, name, response.Code, got, response.Body)
			}
		}
	}
}
