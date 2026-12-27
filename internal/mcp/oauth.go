package mcp

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
	"github.com/JiaCheng2004/Polaris/internal/transport"
	"github.com/golang-jwt/jwt/v5"
)

// validSigningMethods are the asymmetric algorithms the resource server accepts.
var validSigningMethods = []string{"RS256", "RS384", "RS512", "ES256", "ES384", "ES512"}

// OAuthConfig configures the MCP OAuth 2.1 resource server (RFC 9728).
type OAuthConfig struct {
	ResourceURI          string
	AuthorizationServers []string
	JWKSCacheTTL         time.Duration
}

// Claims are the validated token claims relevant to MCP authorization. Only issuer and
// subject together name a user.
type Claims struct {
	Issuer  string
	Subject string
	Scopes  []string
}

// ResourceServer validates bearer JWTs with the keys of the configured authorization
// servers, and describes itself to clients with the metadata of RFC 9728. The tokens are
// never passed on to upstream servers.
type ResourceServer struct {
	cfg      OAuthConfig
	endpoint string // the address of /mcp for clients
	metadata string // and that of its metadata
	http     *http.Client
	grace    time.Duration

	mu   sync.Mutex
	keys map[string]*issuerKeys
}

// ScopeAll is the scope that permits every tool.
const ScopeAll = "mcp"

const maxMCPJWTBytes = 16 << 10

// NewResourceServer builds a resource server. A nil client stands for a default one.
func NewResourceServer(cfg OAuthConfig, httpClient *http.Client) *ResourceServer {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	// Discovery and JWKS endpoints are issuer-bound security metadata. Following
	// redirects would let a compromised endpoint move the fetch to an unrelated
	// origin (or an internal address) and makes issuer validation ambiguous. Clone
	// caller-owned clients and enforce an exact endpoint request regardless of a
	// permissive caller redirect policy.
	clone := *httpClient
	clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	httpClient = &clone
	httpClient = transport.WrapHTTPClient(httpClient)
	if cfg.JWKSCacheTTL <= 0 {
		cfg.JWKSCacheTTL = time.Hour
	}
	endpoint, metadata := addresses(cfg.ResourceURI)
	return &ResourceServer{
		cfg: cfg, endpoint: endpoint, metadata: metadata, http: httpClient,
		grace: min(cfg.JWKSCacheTTL, maxKeysGrace), keys: map[string]*issuerKeys{},
	}
}

// MetadataPath is where the gateway has the metadata of /mcp. That of a binding is below it,
// at MetadataPath + "/mcp/" and the ID of the binding.
const MetadataPath = "/.well-known/oauth-protected-resource"

// addresses returns by which addresses clients know /mcp and its metadata. The resource is
// usually /mcp or one binding below it, but a proxy can give it another name.
func addresses(resource string) (endpoint, metadata string) {
	scheme, rest, _ := strings.Cut(strings.TrimRight(resource, "/"), "://")
	host, path, below := strings.Cut(rest, "/")
	if below {
		path = "/" + path
	}
	parent := func(path string) string { return path[:max(strings.LastIndex(path, "/"), 0)] }
	if above := parent(path); !strings.HasSuffix(path, "/mcp") && strings.HasSuffix(above, "/mcp") {
		path = above
	}
	return scheme + "://" + host + path, scheme + "://" + host + parent(path) + MetadataPath
}

// resource returns the address that names what a request is for: a binding, or everything if
// there is no ID.
func (rs *ResourceServer) resource(binding string) string {
	if binding == "" {
		return rs.cfg.ResourceURI
	}
	return rs.endpoint + "/" + url.PathEscape(binding)
}

// MetadataURL returns the address of the metadata for a binding, or for everything if there
// is no ID.
func (rs *ResourceServer) MetadataURL(binding string) string {
	if binding == "" {
		return rs.metadata
	}
	return rs.metadata + "/mcp/" + url.PathEscape(binding)
}

// ProtectedResourceMetadata is the RFC 9728 document for a binding, or for everything if
// there is no ID. Clients must not use it if it names another address than the one that they
// have called.
func (rs *ResourceServer) ProtectedResourceMetadata(binding string) map[string]any {
	return map[string]any{
		"resource":                 rs.resource(binding),
		"authorization_servers":    rs.cfg.AuthorizationServers,
		"scopes_supported":         []string{ScopeAll},
		"bearer_methods_supported": []string{"header"},
	}
}

// ValidateToken parses and verifies a bearer JWT and returns its claims. It
// enforces the signing algorithm allow-list, an allowed issuer, and a required expiry.
// The audience has to be the configured resource or the binding that the request is for,
// if any.
func (rs *ResourceServer) ValidateToken(ctx context.Context, tokenString, binding string) (Claims, error) {
	if len(tokenString) < 20 || len(tokenString) > maxMCPJWTBytes {
		return Claims{}, fmt.Errorf("token size is invalid")
	}
	if err := validateJWTEnvelope(tokenString); err != nil {
		return Claims{}, err
	}
	keyfunc := func(token *jwt.Token) (any, error) {
		iss, err := token.Claims.GetIssuer()
		if err != nil || !rs.issuerAllowed(iss) {
			return nil, fmt.Errorf("issuer not allowed")
		}
		kid, _ := token.Header["kid"].(string)
		if strings.TrimSpace(kid) == "" {
			return nil, fmt.Errorf("key id is required")
		}
		return rs.publicKey(ctx, iss, kid, token.Method.Alg())
	}
	token, err := jwt.Parse(tokenString, keyfunc,
		jwt.WithValidMethods(validSigningMethods),
		jwt.WithAudience(rs.cfg.ResourceURI, rs.resource(binding)),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return Claims{}, err
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return Claims{}, fmt.Errorf("unexpected claims type")
	}
	sub, _ := claims.GetSubject()
	if strings.TrimSpace(sub) == "" {
		return Claims{}, fmt.Errorf("subject claim is required")
	}
	iss, _ := claims.GetIssuer()
	return Claims{Issuer: iss, Subject: sub, Scopes: parseScopes(claims["scope"])}, nil
}

func validateJWTEnvelope(tokenString string) error {
	parts := strings.Split(tokenString, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return fmt.Errorf("token must use compact JWT serialization")
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return fmt.Errorf("token header is not valid base64url")
	}
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fmt.Errorf("token claims are not valid base64url")
	}
	if _, err := base64.RawURLEncoding.DecodeString(parts[2]); err != nil {
		return fmt.Errorf("token signature is not valid base64url")
	}
	if err := jsonstrict.Check(claims); err != nil {
		return fmt.Errorf("token claims are ambiguous: %w", err)
	}
	var protected struct {
		Critical []string `json:"crit"`
		B64      *bool    `json:"b64"`
	}
	if err := jsonstrict.UnmarshalKnown(header, &protected); err != nil {
		return fmt.Errorf("token header is invalid: %w", err)
	}
	if len(protected.Critical) > 0 || protected.B64 != nil && !*protected.B64 {
		return fmt.Errorf("token uses unsupported critical header semantics")
	}
	return nil
}

// issuerAllowed compares issuers exactly: a trailing slash makes another identifier, which
// must not silently select another metadata namespace.
func (rs *ResourceServer) issuerAllowed(iss string) bool {
	return slices.Contains(rs.cfg.AuthorizationServers, iss)
}

func parseScopes(v any) []string {
	scopes, _ := v.(string)
	return strings.Fields(scopes)
}
