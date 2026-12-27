package identity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type apiKeyStoreStub struct {
	credential APIKeyCredential
	err        error
}

func (s apiKeyStoreStub) LookupAPIKey(_ context.Context, id string) (APIKeyCredential, error) {
	if s.err != nil {
		return APIKeyCredential{}, s.err
	}
	if s.credential.ID != id {
		return APIKeyCredential{}, ErrCredentialNotFound
	}
	return s.credential, nil
}

func generateTestKey(t *testing.T, peppers PepperSet) GeneratedAPIKey {
	t.Helper()
	generated, err := GenerateAPIKey(nil, "test", peppers, APIKeyCredential{ProjectID: "project", PrincipalID: "principal"})
	if err != nil {
		t.Fatalf("GenerateAPIKey() error = %v", err)
	}
	return generated
}

func isCredentialVerdict(err error) bool {
	return errors.Is(err, ErrInvalidAPIKey) || errors.Is(err, ErrCredentialNotFound) ||
		errors.Is(err, ErrCredentialRevoked) || errors.Is(err, ErrCredentialExpired)
}

func TestAuthenticateSeparatesUnknownKeysFromLookupFailures(t *testing.T) {
	peppers := PepperSet{ActiveID: "one", Values: map[string][]byte{"one": bytes.Repeat([]byte{0x24}, 32)}}
	generated := generateTestKey(t, peppers)
	databaseDown := errors.New("connection refused")
	for name, test := range map[string]struct {
		storeErr    error
		wantUnknown bool
	}{
		"not found":         {storeErr: ErrCredentialNotFound, wantUnknown: true},
		"wrapped not found": {storeErr: fmt.Errorf("lookup: %w", ErrCredentialNotFound), wantUnknown: true},
		"database down":     {storeErr: databaseDown},
		"pool exhausted":    {storeErr: fmt.Errorf("lookup: %w", context.DeadlineExceeded)},
		"caller gone":       {storeErr: fmt.Errorf("lookup: %w", context.Canceled)},
	} {
		t.Run(name, func(t *testing.T) {
			authenticator := APIKeyAuthenticator{Store: apiKeyStoreStub{err: test.storeErr}, Peppers: peppers}
			_, err := authenticator.Authenticate(context.Background(), generated.Plaintext)
			if err == nil {
				t.Fatal("Authenticate() succeeded without a credential")
			}
			if got := errors.Is(err, ErrCredentialNotFound); got != test.wantUnknown {
				t.Fatalf("Authenticate() error = %v, credential unknown = %t, want %t", err, got, test.wantUnknown)
			}
			if !test.wantUnknown && (isCredentialVerdict(err) || !errors.Is(err, test.storeErr)) {
				t.Fatalf("Authenticate() error = %v, want the cause of the failed lookup", err)
			}
			if strings.Contains(err.Error(), generated.Plaintext) {
				t.Fatal("the error, which is logged, contains the key")
			}
		})
	}
}

func TestAuthenticateReportsUnverifiableCredentialAsServerFault(t *testing.T) {
	peppers := PepperSet{ActiveID: "one", Values: map[string][]byte{"one": bytes.Repeat([]byte{0x24}, 32)}}
	generated := generateTestKey(t, peppers)
	rotatedAway := PepperSet{ActiveID: "two", Values: map[string][]byte{"two": bytes.Repeat([]byte{0x25}, 32)}}
	authenticators := map[string]APIKeyAuthenticator{
		"pepper no longer configured": {Store: apiKeyStoreStub{credential: generated.Credential}, Peppers: rotatedAway},
		"store not configured":        {Peppers: peppers},
	}
	const scheme, version, salt, digest = 0, 1, 3, 4
	fields := strings.Split(generated.Credential.SecretHash, apiKeyHashSeparator)
	for name, damaged := range map[string][]string{
		"nothing stored":  {},
		"digest missing":  fields[:digest],
		"field too many":  append(slices.Clone(fields), ""),
		"other scheme":    replaced(fields, scheme, "md5"),
		"other version":   replaced(fields, version, "9"),
		"salt no base64":  replaced(fields, salt, "?"),
		"short salt":      replaced(fields, salt, fields[salt][:4]),
		"digest no text":  replaced(fields, digest, "?"),
		"shorter digest":  replaced(fields, digest, fields[digest][:4]),
		"digest is empty": replaced(fields, digest, ""),
	} {
		credential := generated.Credential
		credential.SecretHash = strings.Join(damaged, apiKeyHashSeparator)
		authenticators[name] = APIKeyAuthenticator{Store: apiKeyStoreStub{credential: credential}, Peppers: peppers}
	}
	for name, authenticator := range authenticators {
		t.Run(name, func(t *testing.T) {
			_, err := authenticator.Authenticate(context.Background(), generated.Plaintext)
			if err == nil || isCredentialVerdict(err) || strings.Contains(err.Error(), generated.Plaintext) {
				t.Fatalf("Authenticate() error = %v, want an error that does not blame or contain the key", err)
			}
		})
	}
}

func replaced(fields []string, index int, value string) []string {
	changed := slices.Clone(fields)
	changed[index] = value
	return changed
}

func TestAuthenticateRevealsCredentialStateOnlyToItsHolder(t *testing.T) {
	peppers := PepperSet{ActiveID: "one", Values: map[string][]byte{"one": bytes.Repeat([]byte{0x24}, 32)}}
	generated := generateTestKey(t, peppers)
	past := time.Now().Add(-time.Hour)
	revoked, expired := generated.Credential, generated.Credential
	revoked.RevokedAt = &past
	expired.ExpiresAt = &past
	guess := generated.Credential.KeyPrefix + "_" + strings.Repeat("a", 52)
	for name, credential := range map[string]APIKeyCredential{"revoked": revoked, "expired": expired} {
		t.Run(name, func(t *testing.T) {
			authenticator := APIKeyAuthenticator{Store: apiKeyStoreStub{credential: credential}, Peppers: peppers}
			if _, err := authenticator.Authenticate(context.Background(), guess); !errors.Is(err, ErrInvalidAPIKey) {
				t.Fatalf("Authenticate(wrong secret) error = %v, want ErrInvalidAPIKey", err)
			}
		})
	}
}

func TestGenerateAPIKeyProducesVerifiableHashForEveryAcceptedPepperID(t *testing.T) {
	pepper := bytes.Repeat([]byte{0x24}, 32)
	padded := PepperSet{ActiveID: " one ", Values: map[string][]byte{"one": pepper}}
	generated := generateTestKey(t, padded)
	authenticator := APIKeyAuthenticator{Store: apiKeyStoreStub{credential: generated.Credential}, Peppers: padded}
	if _, err := authenticator.Authenticate(context.Background(), generated.Plaintext); err != nil {
		t.Fatalf("Authenticate(padded pepper id) error = %v", err)
	}

	// "$" separates the fields of the stored hash.
	ambiguous := PepperSet{ActiveID: "2026$q1", Values: map[string][]byte{"2026$q1": pepper}}
	if _, err := GenerateAPIKey(nil, "test", ambiguous, APIKeyCredential{ProjectID: "p", PrincipalID: "s"}); !errors.Is(err, ErrInvalidPepperConfig) {
		t.Fatalf("GenerateAPIKey(ambiguous pepper id) error = %v, want ErrInvalidPepperConfig", err)
	}
}

func TestNewPepperSet(t *testing.T) {
	configured := map[string]string{"old": strings.Repeat("a", 32), "new": strings.Repeat("b", 32)}
	peppers, err := NewPepperSet("new", configured)
	if err != nil {
		t.Fatalf("NewPepperSet() error = %v", err)
	}
	if id, value := peppers.Active(); id != "new" || string(value) != configured["new"] || len(peppers.Values) != 2 {
		t.Fatalf("peppers = %+v", peppers)
	}
	ClearPepperSet(&peppers)
	if configured["new"] != strings.Repeat("b", 32) || len(peppers.Values) != 0 {
		t.Fatal("clearing the set must erase the copies and leave the configuration")
	}
	for name, active := range map[string]string{"none": "", "unknown": "other"} {
		if _, err := NewPepperSet(active, configured); !errors.Is(err, ErrInvalidPepperConfig) {
			t.Errorf("active pepper %s: error = %v", name, err)
		}
	}
	for id, value := range map[string]string{" ": strings.Repeat("c", 32), "short": strings.Repeat("c", 31)} {
		other := maps.Clone(configured)
		other[id] = value
		if _, err := NewPepperSet("new", other); !errors.Is(err, ErrInvalidPepperConfig) {
			t.Errorf("pepper %q of %d bytes beside the active one: error = %v", id, len(value), err)
		}
	}
}

func TestGenerateAPIKeyNeedsAnOwner(t *testing.T) {
	peppers := PepperSet{ActiveID: "one", Values: map[string][]byte{"one": bytes.Repeat([]byte{0x24}, 32)}}
	for name, credential := range map[string]APIKeyCredential{"project": {PrincipalID: "principal"}, "account": {ProjectID: "project", PrincipalID: " "}} {
		if generated, err := GenerateAPIKey(nil, "test", peppers, credential); err == nil {
			t.Errorf("a key without a %s was made: %+v", name, generated.Credential)
		}
	}
	generated, err := GenerateAPIKey(nil, " Live ", peppers, APIKeyCredential{ProjectID: "project", PrincipalID: "principal"})
	if err != nil || !strings.HasPrefix(generated.Plaintext, "plr_live_") || !strings.HasPrefix(generated.Plaintext, generated.Credential.KeyPrefix+"_") {
		t.Errorf("key of the environment live = %+v, %v", generated.Credential, err)
	}
}

func TestValidCredentialID(t *testing.T) {
	for id, want := range map[string]bool{
		"abcdefghijkl2345": true, "": false, "abcdefghijkl234": false, "abcdefghijkl23456": false,
		"ABCDEFGHIJKL2345": false, "abcdefghijkl2341": false, "abcdefghijkl234\x00": false,
	} {
		if ValidCredentialID(id) != want {
			t.Errorf("ValidCredentialID(%q) = %t", id, !want)
		}
	}
}

func TestParseAPIKey(t *testing.T) {
	const id = "abcdefghijkl2345"
	secret := strings.Repeat("az27", 13)
	parsed, err := ParseAPIKey("plr_az09_" + id + "_" + secret)
	if err != nil || parsed != (ParsedAPIKey{Environment: "az09", CredentialID: id, Secret: secret}) {
		t.Fatalf("ParseAPIKey() = %+v, %v", parsed, err)
	}
	for name, key := range map[string]string{
		"nothing":                "",
		"another prefix":         "sk_live_" + id + "_" + secret,
		"no environment":         "plr_" + id + "_" + secret,
		"empty environment":      "plr__" + id + "_" + secret,
		"upper-case environment": "plr_Live_" + id + "_" + secret,
		"sign after the letters": "plr_li{ve_" + id + "_" + secret,
		"sign before them":       "plr_li`ve_" + id + "_" + secret,
		"sign after the digits":  "plr_li:ve_" + id + "_" + secret,
		"sign before the digits": "plr_li/ve_" + id + "_" + secret,
		"short ID":               "plr_live_" + id[1:] + "_" + secret,
		"no secret":              "plr_live_" + id,
		"empty secret":           "plr_live_" + id + "_",
		"short secret":           "plr_live_" + id + "_" + secret[1:],
		"long secret":            "plr_live_" + id + "_" + secret + "a",
		"digit of no secret":     "plr_live_" + id + "_1" + secret[1:],
		"sign in the secret":     "plr_live_" + id + "_{" + secret[1:],
		"something behind it":    "plr_live_" + id + "_" + secret + "_a",
		"white space":            " plr_live_" + id + "_" + secret,
	} {
		if parsed, err := ParseAPIKey(key); !errors.Is(err, ErrInvalidAPIKey) || parsed != (ParsedAPIKey{}) {
			t.Errorf("%s: ParseAPIKey(%q) = %+v, %v", name, key, parsed, err)
		}
	}
}

func TestAPIKeyGenerateParseAndAuthenticate(t *testing.T) {
	pepper := bytes.Repeat([]byte{0x42}, 32)
	peppers := PepperSet{ActiveID: "primary", Values: map[string][]byte{"primary": pepper}}
	random := bytes.NewReader(bytes.Repeat([]byte{0x17}, apiKeyIDBytes+apiKeySecretBytes+apiKeySaltBytes))
	generated, err := GenerateAPIKey(random, "live", peppers, APIKeyCredential{
		OrganizationID: "organization-1",
		ProjectID:      "project-1",
		PrincipalID:    "service-1",
		Roles:          []string{"service"},
		Actions:        []Action{ActionInteract},
	})
	if err != nil {
		t.Fatalf("GenerateAPIKey() error = %v", err)
	}
	parsed, err := ParseAPIKey(generated.Plaintext)
	if err != nil {
		t.Fatalf("ParseAPIKey() error = %v", err)
	}
	if parsed.CredentialID != generated.Credential.ID || generated.Credential.SecretHash == generated.Plaintext {
		t.Fatalf("generated credential does not separate lookup ID and secret: %#v", generated.Credential)
	}

	now := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	authenticator := APIKeyAuthenticator{
		Store:   apiKeyStoreStub{credential: generated.Credential},
		Peppers: peppers,
		Now:     func() time.Time { return now },
	}
	principal, err := authenticator.Authenticate(context.Background(), generated.Plaintext)
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	want := Principal{
		ID: "service-1", OrganizationID: "organization-1", ProjectID: "project-1", Kind: PrincipalServiceAccount, CredentialID: generated.Credential.ID,
		TokenSource: "api_key", Roles: []string{"service"}, Actions: []Action{ActionInteract}, AuthenticatedAt: now,
	}
	if !reflect.DeepEqual(principal, want) {
		t.Fatalf("principal = %+v, want %+v", principal, want)
	}
}

// A record that belongs to nobody gives no rights, whatever its secret is.
func TestAuthenticateNeedsAnOwner(t *testing.T) {
	peppers := PepperSet{ActiveID: "one", Values: map[string][]byte{"one": bytes.Repeat([]byte{0x24}, 32)}}
	generated := generateTestKey(t, peppers)
	for name, change := range map[string]func(*APIKeyCredential){
		"project": func(c *APIKeyCredential) { c.ProjectID = "" },
		"account": func(c *APIKeyCredential) { c.PrincipalID = "" },
	} {
		credential := generated.Credential
		change(&credential)
		authenticator := APIKeyAuthenticator{Store: apiKeyStoreStub{credential: credential}, Peppers: peppers}
		if principal, err := authenticator.Authenticate(t.Context(), generated.Plaintext); !errors.Is(err, ErrCredentialNotFound) {
			t.Errorf("a key without a %s belongs to %+v, %v", name, principal, err)
		}
	}
}

func TestAPIKeysExpire(t *testing.T) {
	peppers := PepperSet{ActiveID: "one", Values: map[string][]byte{"one": bytes.Repeat([]byte{0x24}, 32)}}
	generated := generateTestKey(t, peppers)
	now := time.Date(2001, time.July, 11, 12, 0, 0, 0, time.UTC)
	for name, test := range map[string]struct {
		clock   func() time.Time
		expires time.Time
		want    error
	}{
		"in a moment":             {func() time.Time { return now }, now.Add(time.Microsecond), nil},
		"now":                     {func() time.Time { return now }, now, ErrCredentialExpired},
		"now, elsewhere":          {func() time.Time { return now }, now.In(time.FixedZone("", 3600)), ErrCredentialExpired},
		"later, by the real time": {nil, time.Now().Add(time.Hour), nil},
		"past, by the real time":  {nil, time.Now().Add(-time.Second), ErrCredentialExpired},
	} {
		credential := generated.Credential
		credential.ExpiresAt = &test.expires
		authenticator := APIKeyAuthenticator{Store: apiKeyStoreStub{credential: credential}, Peppers: peppers, Now: test.clock}
		if _, err := authenticator.Authenticate(t.Context(), generated.Plaintext); !errors.Is(err, test.want) {
			t.Errorf("%s: error = %v, want %v", name, err, test.want)
		}
	}
}

func TestAPIKeyAuthenticationRejectsMutationRevocationAndExpiry(t *testing.T) {
	peppers := PepperSet{ActiveID: "one", Values: map[string][]byte{"one": bytes.Repeat([]byte{0x24}, 32)}}
	random := bytes.NewReader(bytes.Repeat([]byte{0x29}, apiKeyIDBytes+apiKeySecretBytes+apiKeySaltBytes))
	generated, err := GenerateAPIKey(random, "test", peppers, APIKeyCredential{ProjectID: "p", PrincipalID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	authenticator := APIKeyAuthenticator{Store: apiKeyStoreStub{credential: generated.Credential}, Peppers: peppers, Now: func() time.Time { return now }}
	mutated := generated.Plaintext[:len(generated.Plaintext)-1] + "a"
	if _, err := authenticator.Authenticate(context.Background(), mutated); !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("mutated key error = %v", err)
	}

	revoked := generated.Credential
	revokedAt := now.Add(-time.Minute)
	revoked.RevokedAt = &revokedAt
	authenticator.Store = apiKeyStoreStub{credential: revoked}
	if _, err := authenticator.Authenticate(context.Background(), generated.Plaintext); !errors.Is(err, ErrCredentialRevoked) {
		t.Fatalf("revoked key error = %v", err)
	}

	expired := generated.Credential
	expiresAt := now
	expired.ExpiresAt = &expiresAt
	authenticator.Store = apiKeyStoreStub{credential: expired}
	if _, err := authenticator.Authenticate(context.Background(), generated.Plaintext); !errors.Is(err, ErrCredentialExpired) {
		t.Fatalf("expired key error = %v", err)
	}
}

func TestAPIKeyAuthenticationRejectsEnvironmentPrefixRewrite(t *testing.T) {
	peppers := PepperSet{ActiveID: "current", Values: map[string][]byte{"current": bytes.Repeat([]byte{0x31}, 32)}}
	generated, err := GenerateAPIKey(bytes.NewReader(bytes.Repeat([]byte{0x42}, 128)), "prod", peppers, APIKeyCredential{
		ProjectID: "project", PrincipalID: "principal",
	})
	if err != nil {
		t.Fatalf("GenerateAPIKey() error = %v", err)
	}
	authenticator := APIKeyAuthenticator{Store: apiKeyStoreStub{credential: generated.Credential}, Peppers: peppers}
	mutated := strings.Replace(generated.Plaintext, "plr_prod_", "plr_dev_", 1)
	if _, err := authenticator.Authenticate(context.Background(), mutated); !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("Authenticate(environment rewrite) error = %v, want ErrInvalidAPIKey", err)
	}
}

func TestPepperRotationRetainsOldCredentialVerification(t *testing.T) {
	oldPeppers := PepperSet{ActiveID: "old", Values: map[string][]byte{"old": bytes.Repeat([]byte{0x11}, 32)}}
	random := bytes.NewReader(bytes.Repeat([]byte{0x31}, apiKeyIDBytes+apiKeySecretBytes+apiKeySaltBytes))
	generated, err := GenerateAPIKey(random, "live", oldPeppers, APIKeyCredential{ProjectID: "p", PrincipalID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	rotated := PepperSet{ActiveID: "new", Values: map[string][]byte{
		"old": bytes.Repeat([]byte{0x11}, 32),
		"new": bytes.Repeat([]byte{0x22}, 32),
	}}
	authenticator := APIKeyAuthenticator{Store: apiKeyStoreStub{credential: generated.Credential}, Peppers: rotated}
	if _, err := authenticator.Authenticate(context.Background(), generated.Plaintext); err != nil {
		t.Fatalf("rotated Authenticate() error = %v", err)
	}
}
