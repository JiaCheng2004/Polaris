package middleware

import (
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// The example in docs/AUTHENTICATION.md. The signature has been calculated with openssl.
const (
	exampleSecret    = "external-test-secret"
	exampleTime      = 1777118400
	exampleClaims    = `{"sub":"ada","project_id":"proj_1","allowed_models":["openai/*"],"allowed_modalities":["chat"]}`
	exampleSignature = "7b3f746d16ef6a2aa0afce5a361e26c70b7b63d3666741b791e4903609a9d568"
)

func externalConfig() config.ExternalAuthConfig {
	return config.ExternalAuthConfig{Provider: "signed_headers", SharedSecret: exampleSecret, MaxClockSkew: time.Minute}
}

func encodeClaims(claims string) string { return base64.RawURLEncoding.EncodeToString([]byte(claims)) }

func externalRequest(claims, timestamp, signature string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	request.Header.Set(externalClaimsHeader, claims)
	request.Header.Set(externalTimestampHeader, timestamp)
	request.Header.Set(externalSignatureHeader, signature)
	return request
}

// vouch returns a request that the proxy has signed.
func vouch(claims string, at time.Time) *http.Request {
	timestamp, encoded := strconv.FormatInt(at.Unix(), 10), encodeClaims(claims)
	return externalRequest(encoded, timestamp, hex.EncodeToString(signExternalClaims(exampleSecret, timestamp, encoded)))
}

func TestExternalCaller(t *testing.T) {
	documentation, err := os.ReadFile("../../../docs/AUTHENTICATION.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{exampleSecret, strconv.Itoa(exampleTime), exampleClaims, exampleSignature} {
		if !strings.Contains(string(documentation), text) {
			t.Errorf("the documentation does not contain %s", text)
		}
	}

	now := time.Unix(exampleTime, 0)
	want := AuthContext{
		ProjectID: "proj_1", KeyID: "external:ada", OwnerID: "ada", AllowedModels: []string{"openai/*"},
		AllowedModalities: []modality.Modality{modality.ModalityChat}, TokenSource: "external",
	}
	padded := base64.URLEncoding.EncodeToString([]byte(exampleClaims))
	timestamp := strconv.Itoa(exampleTime)
	for name, request := range map[string]*http.Request{
		"as documented":     externalRequest(encodeClaims(exampleClaims), timestamp, exampleSignature),
		"with a version":    externalRequest(encodeClaims(exampleClaims), timestamp, "v1="+exampleSignature),
		"in capital digits": externalRequest(encodeClaims(exampleClaims), timestamp, strings.ToUpper(exampleSignature)),
		"padded claims":     externalRequest(padded, timestamp, hex.EncodeToString(signExternalClaims(exampleSecret, timestamp, padded))),
		"a slow clock":      vouch(exampleClaims, now.Add(-time.Minute)),
		"a fast clock":      vouch(exampleClaims, now.Add(time.Minute)),
	} {
		if got, err := externalCaller(request, externalConfig(), now); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: caller = %+v, %v\nwant %+v", name, got, err, want)
		}
	}
}

func TestExternalClaims(t *testing.T) {
	now := time.Unix(exampleTime, 0)
	for claims, want := range map[string]AuthContext{
		`{"sub":"ada"}`: {KeyID: "external:ada", OwnerID: "ada", AllowedModels: everything(), AllowedModalities: allModalities()},
		`{"sub":"ada","key_id":"k","key_prefix":"p","is_admin":true,"rate_limit":"5/min","allowed_models":[],"allowed_modalities":[],"expires_at":null}`: {
			KeyID: "k", OwnerID: "ada", KeyPrefix: "p", IsAdmin: true, RateLimit: "5/min", AllowedModels: []string{"*"}, AllowedModalities: allModalities(),
		},
		`{"sub":"ada","allowed_models":[""],"allowed_toolsets":["t"],"allowed_mcp_bindings":["b"],"policy_models":["m"],"policy_modalities":["image"],` +
			`"policy_toolsets":["pt"],"policy_mcp_bindings":["pb"],"expires_at":` + strconv.Itoa(exampleTime+1) + `}`: {
			KeyID: "external:ada", OwnerID: "ada", AllowedModels: []string{""}, AllowedModalities: allModalities(), AllowedToolsets: []string{"t"}, AllowedMCPBindings: []string{"b"},
			PolicyModels: []string{"m"}, PolicyModalities: []modality.Modality{modality.ModalityImage}, PolicyToolsets: []string{"pt"}, PolicyMCPBindings: []string{"pb"},
		},
		`{"sub":"ada","expires_at":"` + now.Add(time.Second).Format(time.RFC3339) + `"}`: {
			KeyID: "external:ada", OwnerID: "ada", AllowedModels: everything(), AllowedModalities: allModalities(),
		},
	} {
		want.TokenSource = "external"
		if got, err := externalCaller(vouch(claims, now), externalConfig(), now); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: caller = %+v, %v\nwant %+v", claims, got, err, want)
		}
	}
}

func TestExternalRefusals(t *testing.T) {
	now := time.Unix(exampleTime, 0)
	timestamp, claims := strconv.Itoa(exampleTime), encodeClaims(exampleClaims)
	other := encodeClaims(strings.Replace(exampleClaims, "ada", "bob", 1))
	// The largest claims, and one character more.
	large := `{"sub":"` + strings.Repeat("a", 32<<10-10) + `"}`
	for name, test := range map[string]struct {
		request *http.Request
		code    string // empty if it is accepted
	}{
		"no claims":                {externalRequest("", timestamp, exampleSignature), "missing_external_auth"},
		"no time":                  {externalRequest(claims, "", exampleSignature), "missing_external_auth"},
		"no signature":             {externalRequest(claims, timestamp, ""), "missing_external_auth"},
		"the claims of another":    {externalRequest(other, timestamp, exampleSignature), "invalid_external_auth_signature"},
		"another time":             {externalRequest(claims, strconv.Itoa(exampleTime+1), exampleSignature), "invalid_external_auth_signature"},
		"a moved line break":       {externalRequest(claims[1:], timestamp+claims[:1], exampleSignature), "invalid_external_auth_timestamp"},
		"part of the signature":    {externalRequest(claims, timestamp, exampleSignature[:62]), "invalid_external_auth_signature"},
		"more than the signature":  {externalRequest(claims, timestamp, exampleSignature+"00"), "invalid_external_auth_signature"},
		"an empty signature":       {externalRequest(claims, timestamp, "v1="), "invalid_external_auth_signature"},
		"no hexadecimal signature": {externalRequest(claims, timestamp, strings.Repeat("x", 64)), "invalid_external_auth_signature"},
		"half a signature":         {externalRequest(claims, timestamp, exampleSignature+"x"), "invalid_external_auth_signature"},
		"a date":                   {externalRequest(claims, "2026-04-25T12:00:00Z", exampleSignature), "invalid_external_auth_timestamp"},
		"a huge time":              {externalRequest(claims, strings.Repeat("9", 30), exampleSignature), "invalid_external_auth_timestamp"},
		"the end of time":          {vouch(exampleClaims, time.Unix(1<<62, 0)), "external_auth_timestamp_expired"},
		"the beginning of time":    {vouch(exampleClaims, time.Unix(-1<<62, 0)), "external_auth_timestamp_expired"},
		"too old":                  {vouch(exampleClaims, now.Add(-time.Minute-time.Second)), "external_auth_timestamp_expired"},
		"too early":                {vouch(exampleClaims, now.Add(time.Minute+time.Second)), "external_auth_timestamp_expired"},
		"the largest claims":       {vouch(large, now), ""},
		"too large claims":         {vouch(large+"   ", now), "invalid_external_auth_claims"},
		"no subject":               {vouch(`{"project_id":"proj_1"}`, now), "invalid_external_auth_claims"},
		"a blank subject":          {vouch(`{"sub":" "}`, now), "invalid_external_auth_claims"},
		"two subjects":             {vouch(`{"sub":"ada","sub":"bob"}`, now), "invalid_external_auth_claims"},
		"an unknown claim":         {vouch(`{"sub":"ada","admin":true}`, now), "invalid_external_auth_claims"},
		"another spelling":         {vouch(`{"sub":"ada","Is_Admin":true}`, now), "invalid_external_auth_claims"},
		"an unknown modality":      {vouch(`{"sub":"ada","allowed_modalities":["smell"]}`, now), "invalid_external_auth_claims"},
		"an unknown policy":        {vouch(`{"sub":"ada","policy_modalities":["smell"]}`, now), "invalid_external_auth_claims"},
		"no object":                {vouch(`["ada"]`, now), "invalid_external_auth_claims"},
		"an unclear end":           {vouch(`{"sub":"ada","expires_at":"tomorrow"}`, now), "invalid_external_auth_claims"},
		"at the end":               {vouch(`{"sub":"ada","expires_at":`+timestamp+`}`, now), "external_auth_claims_expired"},
	} {
		_, err := externalCaller(test.request, externalConfig(), now)
		if test.code == "" && err == nil {
			continue
		}
		if refusal := apierror.From(err); test.code == "" || err == nil || refusal.Status != http.StatusUnauthorized || refusal.Code != test.code {
			t.Errorf("%s: %v, want %q", name, err, test.code)
		}
	}

	// Without a secret, everybody could sign.
	unprotected := externalConfig()
	unprotected.SharedSecret = ""
	request := externalRequest(claims, timestamp, hex.EncodeToString(signExternalClaims("", timestamp, claims)))
	if _, err := externalCaller(request, unprotected, now); err == nil || apierror.From(err).Code != "external_auth_secret_missing" {
		t.Errorf("without a secret: %v", err)
	}
}

func TestExternalAuthentication(t *testing.T) {
	var seen AuthContext
	engine := authFixture{mode: config.AuthModeExternal, adapt: func(cfg *config.Config) { cfg.Auth.External = externalConfig() }}.router(&seen)
	if response := serve(engine, vouch(exampleClaims, time.Now())); response.Code != http.StatusNoContent {
		t.Fatalf("status = %d: %s", response.Code, response.Body)
	}
	if seen.Mode != "external" || seen.OwnerID != "ada" || !seen.AllowsModel("openai/x") || seen.AllowsModel("google/x") {
		t.Errorf("caller = %+v", seen)
	}
}
