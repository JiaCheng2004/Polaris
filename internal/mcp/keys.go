package mcp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
)

const (
	// keysTimeout bounds the wait for the keys of an issuer.
	keysTimeout = 10 * time.Second
	// maxKeysRequests are the requests that lead to the keys: two for the metadata, which
	// can be in two places, and one for the keys themselves.
	maxKeysRequests = 3
	// keysRetryAfter is how long an issuer is left alone after a failure.
	keysRetryAfter = 5 * time.Second
	// unknownKeyInterval limits how often an issuer is asked because of tokens with unknown
	// keys. Anybody can make such tokens up.
	unknownKeyInterval = 30 * time.Second
	// maxKeysGrace bounds how long keys are good for after they have expired, if the issuer
	// cannot be reached. It may have withdrawn them.
	maxKeysGrace = 15 * time.Minute
	// maxMetadataBytes bounds the documents of an issuer.
	maxMetadataBytes = 1 << 20
)

// signingKey is a key that an issuer signs its tokens with.
type signingKey struct {
	publicKey any // *rsa.PublicKey or *ecdsa.PublicKey
	algorithm string
}

func (k signingKey) forAlgorithm(algorithm string) (any, error) {
	if k.algorithm != "" && k.algorithm != algorithm {
		return nil, errors.New("signing key algorithm does not match token")
	}
	return k.publicKey, nil
}

// issuerKeys is what is known about the keys of an issuer. The mutex of the ResourceServer
// protects it.
type issuerKeys struct {
	byID     map[string]signingKey
	expires  time.Time
	fetch    *keysFetch // the one at work, or nil
	failed   time.Time  // when the issuer did not answer, unless it has answered since
	searched time.Time  // when an unknown key was the reason to ask the issuer
}

// find returns a key that can be used at this time, also in the grace period.
func (k *issuerKeys) find(id string, now time.Time, grace time.Duration) (signingKey, bool) {
	key, known := k.byID[id]
	return key, known && !now.After(k.expires.Add(grace))
}

// keysFetch gets the keys of an issuer for everybody who waits for them.
type keysFetch struct {
	done chan struct{}
	err  error
}

// publicKey returns the key with which an issuer has signed a token.
func (rs *ResourceServer) publicKey(ctx context.Context, issuer, id, algorithm string) (any, error) {
	rs.mu.Lock()
	keys := rs.keys[issuer]
	if keys == nil {
		keys = &issuerKeys{}
		rs.keys[issuer] = keys
	}
	now := time.Now()
	key, usable := keys.find(id, now, rs.grace)
	expired := now.After(keys.expires)
	if usable && !expired {
		rs.mu.Unlock()
		return key.forAlgorithm(algorithm)
	}
	due := now.Sub(keys.failed) >= keysRetryAfter && (expired || now.Sub(keys.searched) >= unknownKeyInterval)
	if keys.fetch == nil && due {
		if !expired {
			keys.searched = now
		}
		rs.startFetch(ctx, issuer, keys)
	}
	fetch, unreachable := keys.fetch, keys.failed.After(keys.expires)
	rs.mu.Unlock()

	switch {
	case usable && (fetch == nil || unreachable):
		// The issuer did not answer the last time. If it hangs, nobody else has to wait.
		return key.forAlgorithm(algorithm)
	case fetch == nil:
		return nil, errors.New("the key is unknown, and it is too early to ask the issuer again")
	}
	select {
	case <-fetch.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	rs.mu.Lock()
	key, usable = keys.find(id, time.Now(), rs.grace)
	rs.mu.Unlock()
	switch {
	case usable:
		return key.forAlgorithm(algorithm)
	case fetch.err != nil:
		return nil, fmt.Errorf("get the keys of the issuer: %w", fetch.err)
	}
	return nil, errors.New("the issuer does not have the key")
}

// startFetch gets the keys of an issuer in the background. This must not end with the request
// that came first, and it does not use up the network attempts of that.
func (rs *ResourceServer) startFetch(ctx context.Context, issuer string, keys *issuerKeys) {
	fetch := &keysFetch{done: make(chan struct{})}
	keys.fetch = fetch
	ctx, cancel := execution.WithScope(context.WithoutCancel(ctx), maxKeysRequests, keysTimeout, keysTimeout)
	go func() {
		defer cancel()
		byID, err := rs.fetchKeys(ctx, issuer)
		rs.mu.Lock()
		defer rs.mu.Unlock()
		if now := time.Now(); err == nil {
			keys.byID, keys.expires, keys.failed = byID, now.Add(rs.cfg.JWKSCacheTTL), time.Time{}
		} else {
			keys.failed, keys.searched = now, time.Time{}
		}
		keys.fetch, fetch.err = nil, err
		close(fetch.done)
	}()
}

func (rs *ResourceServer) fetchKeys(ctx context.Context, issuer string) (map[string]signingKey, error) {
	address, err := rs.findKeys(ctx, issuer)
	if err != nil {
		return nil, err
	}
	var document struct {
		Keys []jwk `json:"keys"`
	}
	if err := rs.getJSON(ctx, address, &document); err != nil {
		return nil, err
	}
	keys := make(map[string]signingKey, len(document.Keys))
	for _, k := range document.Keys {
		key, err := k.signingKey()
		if err != nil {
			continue
		}
		if _, duplicate := keys[k.Kid]; duplicate {
			return nil, fmt.Errorf("jwks contains duplicate key id %q", k.Kid)
		}
		keys[k.Kid] = key
	}
	if len(keys) == 0 {
		return nil, errors.New("jwks contained no usable keys")
	}
	return keys, nil
}

// findKeys returns the address of the keys of an issuer. It stands in the metadata, which
// OpenID Connect and OAuth (RFC 8414) have in different places.
func (rs *ResourceServer) findKeys(ctx context.Context, issuer string) (string, error) {
	base, err := metadataAddress(issuer)
	if err != nil || base.RawQuery != "" {
		return "", errors.New("issuer is not an absolute HTTP(S) URL")
	}
	path := strings.TrimRight(base.Path, "/")
	for _, place := range []string{path + "/.well-known/openid-configuration", "/.well-known/oauth-authorization-server" + path} {
		var document struct {
			Issuer string `json:"issuer"`
			Keys   string `json:"jwks_uri"`
		}
		if rs.getJSON(ctx, (&url.URL{Scheme: base.Scheme, Host: base.Host, Path: place}).String(), &document) != nil || document.Issuer != issuer {
			continue
		}
		keys, err := metadataAddress(document.Keys)
		if err == nil && (base.Scheme == "http" || keys.Scheme == "https") {
			return keys.String(), nil
		}
	}
	return "", errors.New("could not discover jwks_uri for token issuer")
}

// metadataAddress parses an address that an issuer has or names.
func metadataAddress(text string) (*url.URL, error) {
	address, err := url.Parse(strings.TrimSpace(text))
	if err != nil {
		return nil, err
	}
	if address.Host == "" || address.User != nil || address.Scheme != "http" && address.Scheme != "https" || address.Fragment != "" {
		return nil, errors.New("not an absolute HTTP(S) URL")
	}
	return address, nil
}

func (rs *ResourceServer) getJSON(ctx context.Context, address string, dst any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	response, err := rs.http.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("OAuth metadata endpoint returned HTTP %d", response.StatusCode)
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json") {
		return errors.New("OAuth metadata endpoint returned a non-JSON content type")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxMetadataBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxMetadataBytes {
		return fmt.Errorf("OAuth metadata endpoint response exceeds %d bytes", maxMetadataBytes)
	}
	return jsonstrict.UnmarshalKnown(body, dst)
}

// jwk is one JSON Web Key.
type jwk struct {
	Kty    string   `json:"kty"`
	Kid    string   `json:"kid"`
	Use    string   `json:"use"`
	Alg    string   `json:"alg"`
	KeyOps []string `json:"key_ops"`
	N      string   `json:"n"`
	E      string   `json:"e"`
	Crv    string   `json:"crv"`
	X      string   `json:"x"`
	Y      string   `json:"y"`
}

func (k jwk) signingKey() (signingKey, error) {
	if strings.TrimSpace(k.Kid) == "" || k.Kid != strings.TrimSpace(k.Kid) {
		return signingKey{}, fmt.Errorf("JWK key id is invalid")
	}
	if k.Use != "" && k.Use != "sig" {
		return signingKey{}, fmt.Errorf("JWK is not a signature key")
	}
	if len(k.KeyOps) > 0 && !slices.Contains(k.KeyOps, "verify") {
		return signingKey{}, fmt.Errorf("JWK does not permit signature verification")
	}
	if k.Alg != "" && !slices.Contains(validSigningMethods, k.Alg) {
		return signingKey{}, fmt.Errorf("JWK signing algorithm is not supported")
	}
	publicKey, err := k.publicKey()
	if err != nil {
		return signingKey{}, err
	}
	if !jwkAlgorithmMatchesKey(k.Alg, publicKey) {
		return signingKey{}, fmt.Errorf("JWK signing algorithm does not match key type")
	}
	return signingKey{publicKey: publicKey, algorithm: k.Alg}, nil
}

func (k jwk) publicKey() (any, error) {
	switch k.Kty {
	case "RSA":
		n, err := b64uBigInt(k.N)
		if err != nil {
			return nil, err
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			return nil, err
		}
		exponent := new(big.Int).SetBytes(eBytes)
		if n.BitLen() < 2048 || n.BitLen() > 8192 || !exponent.IsInt64() {
			return nil, fmt.Errorf("RSA JWK key size is invalid")
		}
		e := exponent.Int64()
		if e < 3 || e > 1<<31-1 || e%2 == 0 {
			return nil, fmt.Errorf("RSA JWK exponent is invalid")
		}
		return &rsa.PublicKey{N: n, E: int(e)}, nil
	case "EC":
		curve, err := curveFor(k.Crv)
		if err != nil {
			return nil, err
		}
		coordinateSize := (curve.Params().BitSize + 7) / 8
		xBytes, err := decodeECJWKCoordinate(k.X, coordinateSize)
		if err != nil {
			return nil, err
		}
		yBytes, err := decodeECJWKCoordinate(k.Y, coordinateSize)
		if err != nil {
			return nil, err
		}
		point := make([]byte, 1+2*coordinateSize)
		point[0] = 4 // SEC 1 uncompressed point form.
		copy(point[1:1+coordinateSize], xBytes)
		copy(point[1+coordinateSize:], yBytes)
		publicKey, err := ecdsa.ParseUncompressedPublicKey(curve, point)
		if err != nil {
			return nil, fmt.Errorf("EC JWK point is invalid")
		}
		return publicKey, nil
	default:
		return nil, fmt.Errorf("unsupported key type: %s", k.Kty)
	}
}

func jwkAlgorithmMatchesKey(algorithm string, key any) bool {
	if algorithm == "" {
		return true
	}
	switch publicKey := key.(type) {
	case *rsa.PublicKey:
		return strings.HasPrefix(algorithm, "RS")
	case *ecdsa.PublicKey:
		switch algorithm {
		case "ES256":
			return publicKey.Curve == elliptic.P256()
		case "ES384":
			return publicKey.Curve == elliptic.P384()
		case "ES512":
			return publicKey.Curve == elliptic.P521()
		}
	}
	return false
}

func b64uBigInt(s string) (*big.Int, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(b), nil
}

func curveFor(crv string) (elliptic.Curve, error) {
	switch crv {
	case "P-256":
		return elliptic.P256(), nil
	case "P-384":
		return elliptic.P384(), nil
	case "P-521":
		return elliptic.P521(), nil
	default:
		return nil, fmt.Errorf("unsupported curve: %s", crv)
	}
}

func decodeECJWKCoordinate(value string, size int) ([]byte, error) {
	coordinate, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil, err
	}
	if len(coordinate) != size {
		return nil, fmt.Errorf("EC JWK coordinate length is invalid")
	}
	return coordinate, nil
}
