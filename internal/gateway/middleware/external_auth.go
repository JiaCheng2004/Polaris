package middleware

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// The headers with which a proxy in front of Polaris vouches for a user.
const (
	externalClaimsHeader    = "X-Polaris-External-Auth"
	externalTimestampHeader = "X-Polaris-External-Auth-Timestamp"
	externalSignatureHeader = "X-Polaris-External-Auth-Signature"
)

// maxExternalClaims is how long the claims can be: 32 KiB in base64.
const maxExternalClaims = (32<<10 + 2) / 3 * 4

// externalClaims is what the proxy says about the user.
type externalClaims struct {
	Subject            string              `json:"sub"`
	ProjectID          string              `json:"project_id"`
	KeyID              string              `json:"key_id"`
	KeyPrefix          string              `json:"key_prefix"`
	IsAdmin            bool                `json:"is_admin"`
	RateLimit          string              `json:"rate_limit"`
	AllowedModels      []string            `json:"allowed_models"`
	AllowedModalities  []modality.Modality `json:"allowed_modalities"`
	AllowedToolsets    []string            `json:"allowed_toolsets"`
	AllowedMCPBindings []string            `json:"allowed_mcp_bindings"`
	PolicyModels       []string            `json:"policy_models"`
	PolicyModalities   []modality.Modality `json:"policy_modalities"`
	PolicyToolsets     []string            `json:"policy_toolsets"`
	PolicyMCPBindings  []string            `json:"policy_mcp_bindings"`
	ExpiresAt          *claimedTime        `json:"expires_at"`
}

// claimedTime is a time in Unix seconds or as RFC 3339 has it.
type claimedTime struct{ time.Time }

func (t *claimedTime) UnmarshalJSON(data []byte) error {
	if seconds, err := strconv.ParseInt(string(data), 10, 64); err == nil {
		t.Time = time.Unix(seconds, 0)
		return nil
	}
	return json.Unmarshal(data, &t.Time)
}

// externalCaller authenticates a user for whom the proxy vouches.
func externalCaller(request *http.Request, cfg config.ExternalAuthConfig, now time.Time) (AuthContext, error) {
	encoded := request.Header.Get(externalClaimsHeader)
	timestamp := request.Header.Get(externalTimestampHeader)
	signature := request.Header.Get(externalSignatureHeader)
	switch {
	case cfg.SharedSecret == "": // Everybody knows that one.
		return AuthContext{}, unauthenticated("external_auth_secret_missing", "External auth shared secret is not configured.")
	case encoded == "" || timestamp == "" || signature == "":
		return AuthContext{}, unauthenticated("missing_external_auth", "Missing external auth headers.")
	case len(encoded) > maxExternalClaims:
		return AuthContext{}, unauthenticated("invalid_external_auth_claims", "External auth claims exceed the supported size.")
	}
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return AuthContext{}, unauthenticated("invalid_external_auth_timestamp", "External auth timestamp must be Unix seconds.")
	}
	if now.Sub(time.Unix(seconds, 0)).Abs() > cfg.MaxClockSkew {
		return AuthContext{}, unauthenticated("external_auth_timestamp_expired", "External auth timestamp is outside the allowed clock skew.")
	}
	given, err := hex.DecodeString(strings.TrimPrefix(signature, "v1="))
	if err != nil || !hmac.Equal(given, signExternalClaims(cfg.SharedSecret, timestamp, encoded)) {
		return AuthContext{}, unauthenticated("invalid_external_auth_signature", "External auth signature is invalid.")
	}

	var claims externalClaims
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil || jsonstrict.Unmarshal(decoded, &claims) != nil {
		return AuthContext{}, unauthenticated("invalid_external_auth_claims", "External auth claims must be one JSON object with known, unique fields.")
	}
	return claims.caller(now)
}

func signExternalClaims(secret, timestamp, encoded string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "\n" + encoded))
	return mac.Sum(nil)
}

func (claims externalClaims) caller(now time.Time) (AuthContext, error) {
	unknown := func(kind modality.Modality) bool { return !kind.Valid() }
	switch {
	case strings.TrimSpace(claims.Subject) == "":
		return AuthContext{}, unauthenticated("invalid_external_auth_claims", "External auth claims must include sub.")
	case claims.ExpiresAt != nil && !claims.ExpiresAt.After(now):
		return AuthContext{}, unauthenticated("external_auth_claims_expired", "External auth claims have expired.")
	case slices.ContainsFunc(claims.AllowedModalities, unknown) || slices.ContainsFunc(claims.PolicyModalities, unknown):
		return AuthContext{}, unauthenticated("invalid_external_auth_claims", "External auth claims include an invalid modality.")
	}
	return AuthContext{
		ProjectID:          claims.ProjectID,
		KeyID:              cmp.Or(claims.KeyID, "external:"+claims.Subject),
		OwnerID:            claims.Subject,
		KeyPrefix:          claims.KeyPrefix,
		RateLimit:          claims.RateLimit,
		AllowedModels:      orEverything(claims.AllowedModels),
		AllowedModalities:  orAllModalities(claims.AllowedModalities),
		AllowedToolsets:    claims.AllowedToolsets,
		AllowedMCPBindings: claims.AllowedMCPBindings,
		PolicyModels:       claims.PolicyModels,
		PolicyModalities:   claims.PolicyModalities,
		PolicyToolsets:     claims.PolicyToolsets,
		PolicyMCPBindings:  claims.PolicyMCPBindings,
		IsAdmin:            claims.IsAdmin,
		TokenSource:        "external",
	}, nil
}
