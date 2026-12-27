package mcp

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/golang-jwt/jwt/v5"
)

func jwkFromRSA(pub rsa.PublicKey, kid string) map[string]any {
	return map[string]any{
		"kty": "RSA",
		"kid": kid,
		"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
}

func signToken(t *testing.T, key *rsa.PrivateKey, kid string, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = kid
	signed, err := tok.SignedString(key)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return signed
}

// documents answers requests by their address.
type documents map[string]string

func (d documents) RoundTrip(r *http.Request) (*http.Response, error) {
	text, found := d[r.URL.String()]
	status := http.StatusOK
	if !found || r.Header.Get("Accept") != "application/json" {
		status = http.StatusNotFound
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(text))}, nil
}

const (
	openID = "/.well-known/openid-configuration"
	oauth  = "/.well-known/oauth-authorization-server"
)

// Every token here has at most one fault, so that it is refused for this and nothing else.
func TestTokens(t *testing.T) {
	plain, declared, unknown := rsaKey(t), rsaKey(t), rsaKey(t)
	curve, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := curve.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	complete := jwkFromRSA(declared.PublicKey, "declared")
	complete["use"], complete["alg"], complete["key_ops"] = "sig", "RS256", []string{"verify"}
	keys, err := json.Marshal(map[string]any{"keys": []any{
		map[string]any{"kty": "oct", "kid": "secret", "k": "AAAA"}, // An unusable key does not spoil the others.
		jwkFromRSA(plain.PublicKey, "plain"), complete,
		map[string]any{"kty": "EC", "kid": "curve", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString(point[1:33]), "y": base64.RawURLEncoding.EncodeToString(point[33:])},
	}})
	if err != nil {
		t.Fatal(err)
	}
	// Somebody else has an issuer, too. It works, but nobody has said that it is trusted.
	const other = "https://other.example"
	web := documents{}
	for _, issuer := range []string{testIssuer, other} {
		web[issuer+openID] = `{"issuer":"` + issuer + `","jwks_uri":"` + issuer + `/keys"}`
		web[issuer+"/keys"] = string(keys)
	}

	for name, test := range map[string]struct {
		change func(token *jwt.Token, claims jwt.MapClaims)
		key    any    // instead of the one that the ID names
		want   string // in the error, or nothing if the token is good
	}{
		"as it should be":                  {func(*jwt.Token, jwt.MapClaims) {}, nil, ""},
		"with another algorithm":           {func(token *jwt.Token, _ jwt.MapClaims) { use(token, jwt.SigningMethodRS512, "plain") }, nil, ""},
		"with the declared algorithm":      {func(token *jwt.Token, _ jwt.MapClaims) { use(token, jwt.SigningMethodRS256, "declared") }, declared, ""},
		"with an elliptic curve":           {func(token *jwt.Token, _ jwt.MapClaims) { use(token, jwt.SigningMethodES256, "curve") }, curve, ""},
		"for several audiences":            {func(_ *jwt.Token, claims jwt.MapClaims) { claims["aud"] = []string{"https://q.example", testResource} }, nil, ""},
		"not with the declared algorithm":  {func(token *jwt.Token, _ jwt.MapClaims) { use(token, jwt.SigningMethodRS512, "declared") }, declared, "algorithm does not match"},
		"with an unusual algorithm":        {func(token *jwt.Token, _ jwt.MapClaims) { use(token, jwt.SigningMethodPS256, "plain") }, nil, "signing method PS256 is invalid"},
		"with the public key as a secret":  {func(token *jwt.Token, _ jwt.MapClaims) { use(token, jwt.SigningMethodHS256, "plain") }, plain.N.Bytes(), "signing method HS256 is invalid"},
		"without a signature":              {func(token *jwt.Token, _ jwt.MapClaims) { use(token, jwt.SigningMethodNone, "plain") }, jwt.UnsafeAllowNoneSignatureType, "compact JWT"},
		"signed by somebody else":          {func(*jwt.Token, jwt.MapClaims) {}, unknown, "signature is invalid"},
		"with an unknown key":              {func(token *jwt.Token, _ jwt.MapClaims) { token.Header["kid"] = "unknown" }, nil, "does not have the key"},
		"with a useless key":               {func(token *jwt.Token, _ jwt.MapClaims) { token.Header["kid"] = "secret" }, nil, "does not have the key"},
		"without a key ID":                 {func(token *jwt.Token, _ jwt.MapClaims) { delete(token.Header, "kid") }, nil, "key id is required"},
		"with a critical extension":        {func(token *jwt.Token, _ jwt.MapClaims) { token.Header["crit"] = []string{"exp"} }, nil, "critical"},
		"of an issuer that is not trusted": {func(_ *jwt.Token, claims jwt.MapClaims) { claims["iss"] = other }, nil, "issuer not allowed"},
		"of almost the same issuer":        {func(_ *jwt.Token, claims jwt.MapClaims) { claims["iss"] = testIssuer + "/" }, nil, "issuer not allowed"},
		"without an issuer":                {func(_ *jwt.Token, claims jwt.MapClaims) { delete(claims, "iss") }, nil, "issuer not allowed"},
		"for another audience":             {func(_ *jwt.Token, claims jwt.MapClaims) { claims["aud"] = "https://q.example/mcp" }, nil, "aud"},
		"without an audience":              {func(_ *jwt.Token, claims jwt.MapClaims) { delete(claims, "aud") }, nil, "aud"},
		"expired":                          {func(_ *jwt.Token, claims jwt.MapClaims) { claims["exp"] = time.Now().Add(-time.Second).Unix() }, nil, "token is expired"},
		"without an expiry":                {func(_ *jwt.Token, claims jwt.MapClaims) { delete(claims, "exp") }, nil, "exp claim is required"},
		"not valid yet":                    {func(_ *jwt.Token, claims jwt.MapClaims) { claims["nbf"] = time.Now().Add(time.Hour).Unix() }, nil, "not valid yet"},
		"without a subject":                {func(_ *jwt.Token, claims jwt.MapClaims) { delete(claims, "sub") }, nil, "subject claim is required"},
		"with an empty subject":            {func(_ *jwt.Token, claims jwt.MapClaims) { claims["sub"] = " " }, nil, "subject claim is required"},
		"too large":                        {func(_ *jwt.Token, claims jwt.MapClaims) { claims["more"] = strings.Repeat("a", maxMCPJWTBytes) }, nil, "token size"},
	} {
		t.Run(name, func(t *testing.T) {
			claims := jwt.MapClaims{"iss": testIssuer, "aud": testResource, "sub": "ada", "exp": time.Now().Add(time.Hour).Unix(), "scope": "mcp:read  mcp:call"}
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
			token.Header["kid"] = "plain"
			test.change(token, claims)
			key := test.key
			if key == nil {
				key = plain
			}
			signed, err := token.SignedString(key)
			if err != nil {
				t.Fatal(err)
			}
			rs := NewResourceServer(OAuthConfig{ResourceURI: testResource, AuthorizationServers: []string{testIssuer}}, &http.Client{Transport: web})
			got, err := rs.ValidateToken(t.Context(), signed, "")
			switch {
			case test.want != "":
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Errorf("error = %v, want %q", err, test.want)
				}
			case err != nil || got.Issuer != testIssuer || got.Subject != "ada" || !slices.Equal(got.Scopes, []string{"mcp:read", "mcp:call"}):
				t.Errorf("claims = %+v, %v", got, err)
			}
		})
	}
}

func rsaKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func use(token *jwt.Token, method jwt.SigningMethod, key string) {
	token.Method, token.Header["alg"], token.Header["kid"] = method, method.Alg(), key
}

func TestSigningKeys(t *testing.T) {
	number := func(n *big.Int) string { return base64.RawURLEncoding.EncodeToString(n.Bytes()) }
	ofSize := func(bits uint) string { return number(new(big.Int).Lsh(big.NewInt(1), bits-1)) }
	for name, test := range map[string]struct {
		change func(k *jwk)
		usable bool
	}{
		"as it should be":              {func(*jwk) {}, true},
		"with all details":             {func(k *jwk) { k.Use, k.Alg, k.KeyOps = "sig", "RS256", []string{"sign", "verify"} }, true},
		"to encrypt":                   {func(k *jwk) { k.Use = "enc" }, false},
		"only to sign":                 {func(k *jwk) { k.KeyOps = []string{"sign"} }, false},
		"for curves":                   {func(k *jwk) { k.Alg = "ES256" }, false},
		"for a secret":                 {func(k *jwk) { k.Alg = "HS256" }, false},
		"a secret":                     {func(k *jwk) { k.Kty = "oct" }, false},
		"without an ID":                {func(k *jwk) { k.Kid = "" }, false},
		"with a space around the ID":   {func(k *jwk) { k.Kid = "k " }, false},
		"without a modulus":            {func(k *jwk) { k.N = "" }, false},
		"with less than 2048 bits":     {func(k *jwk) { k.N = ofSize(2047) }, false},
		"with 8192 bits":               {func(k *jwk) { k.N = ofSize(8192) }, true},
		"with more than 8192 bits":     {func(k *jwk) { k.N = ofSize(8193) }, false},
		"without an exponent":          {func(k *jwk) { k.E = "" }, false},
		"with the exponent 1":          {func(k *jwk) { k.E = number(big.NewInt(1)) }, false},
		"with the exponent 3":          {func(k *jwk) { k.E = number(big.NewInt(3)) }, true},
		"with an even exponent":        {func(k *jwk) { k.E = number(big.NewInt(4)) }, false},
		"with the largest exponent":    {func(k *jwk) { k.E = number(big.NewInt(1<<31 - 1)) }, true},
		"with a larger exponent":       {func(k *jwk) { k.E = number(big.NewInt(1<<31 + 1)) }, false},
		"with an exponent of 65 bits":  {func(k *jwk) { k.E = number(new(big.Int).SetBit(big.NewInt(3), 64, 1)) }, false},
		"with an exponent in Base64":   {func(k *jwk) { k.E = "AQAB==" }, false},
		"with a point on no curve":     {func(k *jwk) { k.Kty, k.Crv, k.X, k.Y = "EC", "P-256", ofSize(256), ofSize(256) }, false},
		"with a point of another size": {func(k *jwk) { k.Kty, k.Crv, k.X, k.Y = "EC", "P-256", ofSize(248), ofSize(256) }, false},
		"on an unknown curve":          {func(k *jwk) { k.Kty, k.Crv, k.X, k.Y = "EC", "P-192", ofSize(192), ofSize(192) }, false},
	} {
		key := jwk{Kty: "RSA", Kid: "k", N: ofSize(2048), E: "AQAB"}
		test.change(&key)
		if _, err := key.signingKey(); test.usable != (err == nil) {
			t.Errorf("a key %s: %v", name, err)
		}
	}
}

// The keys of an issuer decide who gets in, so nobody else may say where they are.
func TestFindKeys(t *testing.T) {
	const a, b = "https://a.example", "https://b.example"
	metadata := func(issuer, keys string) string { return `{"issuer":"` + issuer + `","jwks_uri":"` + keys + `"}` }
	for name, test := range map[string]struct {
		issuer string
		web    documents
		want   string // nothing if there is no address
	}{
		"OpenID Connect":              {a, documents{a + openID: metadata(a, "https://keys.example/all?v=1")}, "https://keys.example/all?v=1"},
		"OpenID Connect below a path": {a + "/t/", documents{a + "/t" + openID: metadata(a+"/t/", a+"/keys")}, a + "/keys"},
		"OAuth":                       {a, documents{a + oauth: metadata(a, a+"/keys")}, a + "/keys"},
		"OAuth below a path":          {a + "/t", documents{a + oauth + "/t": metadata(a+"/t", a+"/keys")}, a + "/keys"},
		"one of them is damaged":      {a, documents{a + openID: `{"issuer":`, a + oauth: metadata(a, a+"/keys")}, a + "/keys"},
		"a private network":           {"http://a:8080", documents{"http://a:8080" + openID: metadata("http://a:8080", "http://a:8080/keys")}, "http://a:8080/keys"},

		"nothing":                       {a, documents{}, ""},
		"metadata of another issuer":    {a, documents{a + openID: metadata(b, b+"/keys")}, ""},
		"an issuer that is named twice": {a, documents{a + openID: `{"issuer":"` + b + `",` + metadata(a, a+"/keys")[1:]}, ""},
		"no keys":                       {a, documents{a + openID: `{"issuer":"` + a + `"}`}, ""},
		"keys without TLS":              {a, documents{a + openID: metadata(a, "http://a.example/keys")}, ""},
		"keys in a file":                {a, documents{a + openID: metadata(a, "file:///etc/keys")}, ""},
		"keys without a host":           {a, documents{a + openID: metadata(a, "https:///keys")}, ""},
		"keys at a relative address":    {a, documents{a + openID: metadata(a, "/keys")}, ""},
		"keys at another protocol":      {"http://a:8080", documents{"http://a:8080" + openID: metadata("http://a:8080", "ftp://a/keys")}, ""},
		"keys that need a password":     {a, documents{a + openID: metadata(a, "https://u:p@a.example/keys")}, ""},
		"keys in a part of a page":      {a, documents{a + openID: metadata(a, a+"/keys#1")}, ""},
		"an issuer with a query":        {a + "?t=1", documents{a + openID: metadata(a+"?t=1", a+"/keys")}, ""},
		"an issuer without a scheme":    {"a.example", documents{}, ""},
	} {
		rs := NewResourceServer(OAuthConfig{ResourceURI: testResource}, &http.Client{Transport: test.web})
		if got, err := rs.findKeys(t.Context(), test.issuer); got != test.want || (err == nil) != (test.want != "") {
			t.Errorf("%s: %q, %v; want %q", name, got, err, test.want)
		}
	}
}

func TestMetadataDocuments(t *testing.T) {
	for name, test := range map[string]struct {
		contentType, body string
		status            int
		usable            bool
	}{
		"JSON":          {"application/json; charset=utf-8", `{}`, http.StatusOK, true},
		"a key set":     {"application/jwk-set+json", `{}`, http.StatusOK, true},
		"a page":        {"text/html", `{}`, http.StatusOK, false},
		"no type":       {"", `{}`, http.StatusOK, false},
		"an error":      {"application/json", `{}`, http.StatusInternalServerError, false},
		"damaged":       {"application/json", `{"a":`, http.StatusOK, false},
		"a large one":   {"application/json", `"` + strings.Repeat("a", maxMetadataBytes-2) + `"`, http.StatusOK, true},
		"too large one": {"application/json", `"` + strings.Repeat("a", maxMetadataBytes-1) + `"`, http.StatusOK, false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header()["Content-Type"] = []string{test.contentType}
			w.WriteHeader(test.status)
			_, _ = io.WriteString(w, test.body)
		}))
		rs := NewResourceServer(OAuthConfig{ResourceURI: testResource}, server.Client())
		if err := rs.getJSON(t.Context(), server.URL, new(any)); test.usable != (err == nil) {
			t.Errorf("%s: %v", name, err)
		}
		server.Close()
	}
}

// Many requests at the wrong moment must not bring the issuer down for good.
func TestFailedIssuerIsLeftAlone(t *testing.T) {
	as := newAuthorizationServer(t, "one")
	as.become("broken")
	synctest.Test(t, func(t *testing.T) {
		rs := as.resource(time.Hour)
		for i, step := range []struct {
			after    time.Duration
			requests int
		}{{0, 2}, {0, 2}, {keysRetryAfter - time.Nanosecond, 2}, {time.Nanosecond, 4}} {
			time.Sleep(step.after)
			if accepted, _ := as.accepts(t, rs, "one"); accepted || as.requests != step.requests {
				t.Errorf("step %d: accepted = %v after %d requests, want %d", i, accepted, as.requests, step.requests)
			}
		}
	})
}

func TestJWTEnvelopeRejectsDuplicateMembersAndCriticalExtensions(t *testing.T) {
	compact := func(header, claims string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(header)) + "." +
			base64.RawURLEncoding.EncodeToString([]byte(claims)) + "." +
			base64.RawURLEncoding.EncodeToString([]byte("signature"))
	}
	for name, token := range map[string]string{
		"duplicate header":  compact(`{"alg":"RS256","alg":"ES256"}`, `{"sub":"user"}`),
		"duplicate claim":   compact(`{"alg":"RS256"}`, `{"sub":"first","sub":"second"}`),
		"critical header":   compact(`{"alg":"RS256","crit":["example"],"example":true}`, `{"sub":"user"}`),
		"unencoded payload": compact(`{"alg":"RS256","b64":false}`, `{"sub":"user"}`),
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateJWTEnvelope(token); err == nil {
				t.Fatal("ambiguous or unsupported JWT envelope was accepted")
			}
		})
	}
}

func TestResourceServerKeyRotation(t *testing.T) {
	key1, _ := rsa.GenerateKey(rand.Reader, 2048)
	key2, _ := rsa.GenerateKey(rand.Reader, 2048)
	servedKid, servedKey := "k1", key1
	var issuer string
	as := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "jwks_uri": issuer + "/jwks"})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{jwkFromRSA(servedKey.PublicKey, servedKid)}})
		}
	}))
	defer as.Close()
	issuer = as.URL

	const resource = "https://p/mcp"
	rs := NewResourceServer(OAuthConfig{ResourceURI: resource, AuthorizationServers: []string{issuer}}, as.Client())

	t1 := signToken(t, key1, "k1", jwt.MapClaims{"iss": issuer, "aud": resource, "sub": "user", "exp": time.Now().Add(time.Hour).Unix()})
	if _, err := rs.ValidateToken(context.Background(), t1, ""); err != nil {
		t.Fatalf("initial token rejected: %v", err)
	}
	// Rotate the signing key; a token with the new kid forces a JWKS refresh.
	servedKid, servedKey = "k2", key2
	t2 := signToken(t, key2, "k2", jwt.MapClaims{"iss": issuer, "aud": resource, "sub": "user", "exp": time.Now().Add(time.Hour).Unix()})
	if _, err := rs.ValidateToken(context.Background(), t2, ""); err != nil {
		t.Fatalf("post-rotation token rejected (refresh failed): %v", err)
	}
}

func TestResourceServerCoalescesRefreshAndRateLimitsUnknownKids(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	var discoveryCalls atomic.Int64
	var keyCalls atomic.Int64
	var issuer string
	as := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			discoveryCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "jwks_uri": issuer + "/jwks"})
		case "/jwks":
			keyCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{jwkFromRSA(key.PublicKey, "k1")}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer as.Close()
	issuer = as.URL
	const resource = "https://p/mcp"
	rs := NewResourceServer(OAuthConfig{ResourceURI: resource, AuthorizationServers: []string{issuer}}, as.Client())
	token := signToken(t, key, "k1", jwt.MapClaims{"iss": issuer, "aud": resource, "sub": "user", "exp": time.Now().Add(time.Hour).Unix()})

	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Go(func() {
			_, err := rs.ValidateToken(context.Background(), token, "")
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent validation failed: %v", err)
		}
	}
	if discoveryCalls.Load() != 1 || keyCalls.Load() != 1 {
		t.Fatalf("initial discovery/JWKS calls = %d/%d, want 1/1", discoveryCalls.Load(), keyCalls.Load())
	}

	for _, kid := range []string{"attacker-1", "attacker-2"} {
		unknown := signToken(t, key, kid, jwt.MapClaims{"iss": issuer, "aud": resource, "sub": "user", "exp": time.Now().Add(time.Hour).Unix()})
		if _, err := rs.ValidateToken(context.Background(), unknown, ""); err == nil {
			t.Fatalf("unknown kid %q unexpectedly validated", kid)
		}
	}
	if discoveryCalls.Load() != 2 || keyCalls.Load() != 2 {
		t.Fatalf("unknown-kid discovery/JWKS calls = %d/%d, want one bounded refresh (2/2 total)", discoveryCalls.Load(), keyCalls.Load())
	}
}

func TestCanceledJWKSRefreshLeaderDoesNotPoisonSharedCache(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	var discoveryCalls atomic.Int64
	var keyCalls atomic.Int64
	var issuer string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			discoveryCalls.Add(1)
			startOnce.Do(func() { close(started) })
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "jwks_uri": issuer + "/jwks"})
		case "/jwks":
			keyCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{jwkFromRSA(key.PublicKey, "k1")}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	issuer = server.URL
	const resource = "https://p/mcp"
	rs := NewResourceServer(OAuthConfig{ResourceURI: resource, AuthorizationServers: []string{issuer}}, server.Client())
	token := signToken(t, key, "k1", jwt.MapClaims{
		"iss": issuer, "aud": resource, "sub": "user", "exp": time.Now().Add(time.Hour).Unix(),
	})

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := rs.ValidateToken(ctx, token, "")
		first <- err
	}()
	<-started
	cancel()
	firstErr := <-first
	close(release)
	if !errors.Is(firstErr, context.Canceled) {
		t.Fatalf("cancelled refresh leader error = %v, want context cancellation", firstErr)
	}
	if _, err := rs.ValidateToken(context.Background(), token, ""); err != nil {
		t.Fatalf("next caller did not share the detached refresh: %v", err)
	}
	if discoveryCalls.Load() != 1 || keyCalls.Load() != 1 {
		t.Fatalf("detached refresh calls = discovery:%d jwks:%d, want 1/1", discoveryCalls.Load(), keyCalls.Load())
	}
}

func TestResourceServerRejectsMetadataRedirectsWithoutMutatingCallerClient(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	var issuer string
	var redirected atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			http.Redirect(w, r, issuer+"/redirected", http.StatusFound)
		case "/redirected":
			redirected.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "jwks_uri": issuer + "/jwks"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	issuer = server.URL

	callerClient := server.Client()
	var callerRedirects atomic.Int64
	callerClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		callerRedirects.Add(1)
		return nil
	}
	const resource = "https://p/mcp"
	rs := NewResourceServer(OAuthConfig{ResourceURI: resource, AuthorizationServers: []string{issuer}}, callerClient)
	token := signToken(t, key, "k1", jwt.MapClaims{
		"iss": issuer, "aud": resource, "sub": "user", "exp": time.Now().Add(time.Hour).Unix(),
	})
	if _, err := rs.ValidateToken(context.Background(), token, ""); err == nil {
		t.Fatal("token unexpectedly validated through redirected issuer metadata")
	}
	if got := redirected.Load(); got != 0 {
		t.Fatalf("resource server followed %d metadata redirects, want 0", got)
	}
	if got := callerRedirects.Load(); got != 0 {
		t.Fatalf("resource server invoked caller redirect policy %d times, want 0", got)
	}

	// The caller-owned client retains its policy; NewResourceServer operates on
	// a shallow clone rather than mutating shared process state.
	response, err := callerClient.Get(issuer + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatalf("caller client redirect: %v", err)
	}
	_ = response.Body.Close()
	if got := callerRedirects.Load(); got != 1 || redirected.Load() != 1 {
		t.Fatalf("caller redirect behavior = policy:%d target:%d, want 1/1", got, redirected.Load())
	}
}

// authorizationServer is an issuer without a network, for tests that have a clock of their own.
type authorizationServer struct {
	mu       sync.Mutex
	keys     map[string]*rsa.PrivateKey // by their ID
	state    string                     // "", "broken" or "hanging"
	requests int
}

const testIssuer, testResource = "https://issuer.example", "https://p.example/mcp"

func newAuthorizationServer(t *testing.T, ids ...string) *authorizationServer {
	t.Helper()
	as := &authorizationServer{keys: map[string]*rsa.PrivateKey{}}
	for _, id := range ids {
		as.keys[id] = rsaKey(t)
	}
	return as
}

func (as *authorizationServer) become(state string) {
	as.mu.Lock()
	defer as.mu.Unlock()
	as.state = state
}

func (as *authorizationServer) RoundTrip(r *http.Request) (*http.Response, error) {
	time.Sleep(time.Second)
	as.mu.Lock()
	defer as.mu.Unlock()
	as.requests++
	document := map[string]any{"issuer": testIssuer, "jwks_uri": testIssuer + "/keys"}
	switch {
	case as.state == "hanging":
		as.mu.Unlock()
		<-r.Context().Done()
		as.mu.Lock()
		return nil, r.Context().Err()
	case as.state == "broken":
		return nil, errors.New("connection refused")
	case r.URL.String() == testIssuer+"/keys":
		var keys []any
		for id, key := range as.keys {
			keys = append(keys, jwkFromRSA(key.PublicKey, id))
		}
		document = map[string]any{"keys": keys}
	case r.URL.String() != testIssuer+"/.well-known/openid-configuration":
		return nil, errors.New("unexpected address " + r.URL.String())
	}
	body, err := json.Marshal(document)
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)),
	}, err
}

// accepts reports whether a token that is signed with a key is accepted, and how long that took.
func (as *authorizationServer) accepts(t *testing.T, rs *ResourceServer, id string) (bool, time.Duration) {
	t.Helper()
	token := signToken(t, as.keys[id], id, jwt.MapClaims{"iss": testIssuer, "aud": testResource, "sub": "ada", "exp": time.Now().Add(time.Hour).Unix()})
	start := time.Now()
	_, err := rs.ValidateToken(t.Context(), token, "")
	return err == nil, time.Since(start)
}

func (as *authorizationServer) resource(ttl time.Duration) *ResourceServer {
	return NewResourceServer(OAuthConfig{ResourceURI: testResource, AuthorizationServers: []string{testIssuer}, JWKSCacheTTL: ttl}, &http.Client{Transport: as})
}

// An issuer that does not answer must neither lock out its users nor keep a key alive that it
// has withdrawn.
func TestKeysOutliveAnOutageForAWhile(t *testing.T) {
	as := newAuthorizationServer(t, "one")
	for _, state := range []string{"broken", "hanging"} {
		for ttl, grace := range map[time.Duration]time.Duration{time.Minute: time.Minute, 2 * time.Hour: 15 * time.Minute} {
			as.become("")
			synctest.Test(t, func(t *testing.T) {
				rs := as.resource(ttl)
				check := func(after time.Duration, want bool, waits time.Duration) {
					t.Helper()
					time.Sleep(after)
					if accepted, waited := as.accepts(t, rs, "one"); accepted != want || waited != waits {
						t.Errorf("%s issuer, keys for %s: accepted = %v after %s; want %v after %s", state, ttl, accepted, waited, want, waits)
					}
				}
				check(0, true, 2*time.Second)
				as.become(state)
				check(ttl, true, 0)
				// Only the first caller after that has to wait for the issuer.
				waits := 2 * time.Second
				if state == "hanging" {
					waits = keysTimeout
				}
				check(time.Nanosecond, true, waits)
				check(0, true, 0)
				check(keysRetryAfter, true, 0)
				check(time.Second, true, 0)
				check(grace-waits-keysRetryAfter-time.Second-time.Nanosecond, true, 0)
				time.Sleep(time.Nanosecond)
				if accepted, _ := as.accepts(t, rs, "one"); accepted {
					t.Errorf("%s issuer, keys for %s: accepted after the grace period", state, ttl)
				}
				// It is asked again, and then everything is as before.
				as.become("")
				time.Sleep(keysTimeout + keysRetryAfter)
				check(0, true, 2*time.Second)
				check(0, true, 0)
				synctest.Wait()
			})
		}
	}
}

// Everybody comes with the new key at once.
func TestIssuerReplacesItsKeys(t *testing.T) {
	as := newAuthorizationServer(t, "old", "new")
	synctest.Test(t, func(t *testing.T) {
		fresh := as.keys["new"]
		delete(as.keys, "new")
		rs := as.resource(time.Hour)
		// The number of network calls of a request says nothing about its login.
		ctx, cancel := execution.WithScope(t.Context(), 1, time.Hour, time.Hour)
		defer cancel()
		validate := func(key *rsa.PrivateKey, id string) error {
			_, err := rs.ValidateToken(ctx, signToken(t, key, id, jwt.MapClaims{
				"iss": testIssuer, "aud": testResource, "sub": "ada", "exp": time.Now().Add(time.Hour).Unix(),
			}), "")
			return err
		}
		if err := validate(as.keys["old"], "old"); err != nil {
			t.Fatal(err)
		}

		// An attempt that fails does not count as one for the new key.
		as.become("broken")
		if err := validate(fresh, "new"); err == nil {
			t.Fatal("an unknown key is accepted")
		}
		as.become("")
		as.keys = map[string]*rsa.PrivateKey{"new": fresh}
		time.Sleep(keysRetryAfter)
		requests := as.requests

		var group sync.WaitGroup
		for i := range 20 {
			group.Go(func() {
				time.Sleep(time.Duration(i) * 50 * time.Millisecond)
				if err := validate(fresh, "new"); err != nil {
					t.Errorf("caller %d: %v", i, err)
				}
			})
		}
		group.Wait()
		if as.requests != requests+2 || execution.Attempts(ctx) != 0 {
			t.Errorf("%d requests to the issuer, %d attempts of the caller", as.requests-requests, execution.Attempts(ctx))
		}
		// The old one has been withdrawn, and tokens with unknown keys must not flood the issuer.
		old := newAuthorizationServer(t, "old").keys["old"]
		for range 5 {
			if err := validate(old, "old"); err == nil {
				t.Error("a withdrawn key is accepted")
			}
		}
		if as.requests != requests+2 {
			t.Errorf("%d requests to the issuer", as.requests-requests)
		}
	})
}

func TestAudience(t *testing.T) {
	as := newAuthorizationServer(t, "one")
	rs := as.resource(time.Hour)
	for audience, want := range map[string]string{ // the bindings that a token for this audience opens
		testResource:                " mcp_1 mcp_2",
		testResource + "/mcp_1":     "mcp_1",
		testResource + "/":          "",
		testResource + "/mcp_1/":    "",
		"https://p.example":         "",
		"https://q.example/mcp":     "",
		"http://p.example/mcp":      "",
		"https://p.example/v1/chat": "",
	} {
		token := signToken(t, as.keys["one"], "one", jwt.MapClaims{"iss": testIssuer, "aud": audience, "sub": "ada", "exp": time.Now().Add(time.Hour).Unix()})
		var opened []string
		for _, binding := range []string{"", "mcp_1", "mcp_2"} {
			claims, err := rs.ValidateToken(t.Context(), token, binding)
			if err != nil {
				continue
			}
			opened = append(opened, binding)
			if claims.Issuer != testIssuer || claims.Subject != "ada" {
				t.Errorf("claims = %+v", claims)
			}
		}
		if got := strings.Join(opened, " "); got != want {
			t.Errorf("a token for %q opens %q, want %q", audience, got, want)
		}
	}
}

func TestAddresses(t *testing.T) {
	for resource, want := range map[string][3]string{ // the metadata, a binding, and its metadata
		"https://gateway.example/mcp":         {"https://gateway.example/.well-known/oauth-protected-resource", "https://gateway.example/mcp/b", "https://gateway.example/.well-known/oauth-protected-resource/mcp/b"},
		"https://gateway.example/mcp/":        {"https://gateway.example/.well-known/oauth-protected-resource", "https://gateway.example/mcp/b", "https://gateway.example/.well-known/oauth-protected-resource/mcp/b"},
		"https://gateway.example/mcp/mcp_abc": {"https://gateway.example/.well-known/oauth-protected-resource", "https://gateway.example/mcp/b", "https://gateway.example/.well-known/oauth-protected-resource/mcp/b"},
		"https://gateway.example":             {"https://gateway.example/.well-known/oauth-protected-resource", "https://gateway.example/b", "https://gateway.example/.well-known/oauth-protected-resource/mcp/b"},
		"https://example.com/polaris/mcp":     {"https://example.com/polaris/.well-known/oauth-protected-resource", "https://example.com/polaris/mcp/b", "https://example.com/polaris/.well-known/oauth-protected-resource/mcp/b"},
		"https://example.com/polaris/mcp/x":   {"https://example.com/polaris/.well-known/oauth-protected-resource", "https://example.com/polaris/mcp/b", "https://example.com/polaris/.well-known/oauth-protected-resource/mcp/b"},
		"https://example.com/polaris/tools":   {"https://example.com/polaris/.well-known/oauth-protected-resource", "https://example.com/polaris/tools/b", "https://example.com/polaris/.well-known/oauth-protected-resource/mcp/b"},
		"http://mcp/mcp":                      {"http://mcp/.well-known/oauth-protected-resource", "http://mcp/mcp/b", "http://mcp/.well-known/oauth-protected-resource/mcp/b"},
		"http://mcp:8080":                     {"http://mcp:8080/.well-known/oauth-protected-resource", "http://mcp:8080/b", "http://mcp:8080/.well-known/oauth-protected-resource/mcp/b"},
		"https://example.com/mcp/mcp":         {"https://example.com/mcp/.well-known/oauth-protected-resource", "https://example.com/mcp/mcp/b", "https://example.com/mcp/.well-known/oauth-protected-resource/mcp/b"},
	} {
		rs := NewResourceServer(OAuthConfig{ResourceURI: resource}, nil)
		if got := [3]string{rs.MetadataURL(""), rs.resource("b"), rs.MetadataURL("b")}; got != want {
			t.Errorf("%s:\n got %q\nwant %q", resource, got, want)
		}
		if got := rs.ProtectedResourceMetadata("")["resource"]; got != resource {
			t.Errorf("%s: resource = %q", resource, got)
		}
	}
	// The ID comes from the caller and stands in a header.
	rs := NewResourceServer(OAuthConfig{ResourceURI: testResource}, nil)
	if got := rs.MetadataURL("a\"b\r\n/c"); !strings.HasSuffix(got, "/mcp/a%22b%0D%0A%2Fc") {
		t.Errorf("MetadataURL() = %q", got)
	}
}
