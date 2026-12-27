// Package identity knows who a caller is and what they may do, and creates and checks the API
// keys of projects. It stores no key, only a keyed hash.
package identity

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	apiKeyPrefix       = "plr"
	apiKeyIDBytes      = 10
	apiKeySecretBytes  = 32
	apiKeySaltBytes    = 16
	apiKeyHashScheme   = "hmac-sha256"
	apiKeyHashVersion  = "v1"
	minimumPepperBytes = 32

	apiKeyHashSeparator = "$"
)

var (
	ErrInvalidAPIKey       = errors.New("invalid API key")
	ErrCredentialNotFound  = errors.New("credential not found")
	ErrCredentialRevoked   = errors.New("credential is revoked")
	ErrCredentialExpired   = errors.New("credential is expired")
	ErrInvalidPepperConfig = errors.New("invalid API key pepper configuration")

	errMalformedKeyHash = errors.New("stored API key hash is malformed")
)

type APIKeyCredential struct {
	ID             string
	Name           string
	OrganizationID string
	ProjectID      string
	PrincipalID    string
	KeyPrefix      string
	SecretHash     string
	Actions        []Action
	Roles          []string
	ExpiresAt      *time.Time
	RevokedAt      *time.Time
}

type APIKeyStore interface {
	LookupAPIKey(ctx context.Context, credentialID string) (APIKeyCredential, error)
}

type APIKeyUsageStore interface {
	UpdateAPIKeyLastUsed(ctx context.Context, projectID, credentialID string) error
}

type PepperSet struct {
	ActiveID string
	Values   map[string][]byte
}

// NewPepperSet copies configured peppers, so that ClearPepperSet can erase the copies.
func NewPepperSet(activeID string, values map[string]string) (PepperSet, error) {
	peppers := PepperSet{ActiveID: activeID, Values: make(map[string][]byte, len(values))}
	for id, value := range values {
		peppers.Values[id] = []byte(value)
	}
	if err := peppers.Validate(); err != nil {
		return PepperSet{}, err
	}
	return peppers, nil
}

// ClearPepperSet erases transient pepper copies after a short-lived operation.
// Long-lived authenticator configuration must not call this while in use.
func ClearPepperSet(peppers *PepperSet) {
	if peppers == nil {
		return
	}
	for keyID, value := range peppers.Values {
		clear(value)
		delete(peppers.Values, keyID)
	}
	peppers.ActiveID = ""
}

func (p PepperSet) Validate() error {
	active, value := p.Active()
	if active == "" {
		return fmt.Errorf("%w: active pepper ID is required", ErrInvalidPepperConfig)
	}
	if strings.Contains(active, apiKeyHashSeparator) {
		return fmt.Errorf("%w: active pepper ID must not contain %q", ErrInvalidPepperConfig, apiKeyHashSeparator)
	}
	if len(value) < minimumPepperBytes {
		return fmt.Errorf("%w: active pepper must contain at least %d bytes", ErrInvalidPepperConfig, minimumPepperBytes)
	}
	for id, candidate := range p.Values {
		if strings.TrimSpace(id) == "" || len(candidate) < minimumPepperBytes {
			return fmt.Errorf("%w: pepper %q must contain at least %d bytes", ErrInvalidPepperConfig, id, minimumPepperBytes)
		}
	}
	return nil
}

// Active returns the pepper for new secrets and its ID.
func (p PepperSet) Active() (string, []byte) {
	id := strings.TrimSpace(p.ActiveID)
	return id, p.Values[id]
}

type GeneratedAPIKey struct {
	Plaintext  string
	Credential APIKeyCredential
}

func GenerateAPIKey(random io.Reader, environment string, peppers PepperSet, credential APIKeyCredential) (GeneratedAPIKey, error) {
	if random == nil {
		random = rand.Reader
	}
	if err := peppers.Validate(); err != nil {
		return GeneratedAPIKey{}, err
	}
	environment = strings.ToLower(strings.TrimSpace(environment))
	if !validAPIKeyComponent(environment) {
		return GeneratedAPIKey{}, fmt.Errorf("environment must contain lowercase ASCII letters or digits")
	}
	if strings.TrimSpace(credential.ProjectID) == "" || strings.TrimSpace(credential.PrincipalID) == "" {
		return GeneratedAPIKey{}, fmt.Errorf("project and principal are required")
	}

	idBytes := make([]byte, apiKeyIDBytes)
	secretBytes := make([]byte, apiKeySecretBytes)
	if _, err := io.ReadFull(random, idBytes); err != nil {
		return GeneratedAPIKey{}, fmt.Errorf("generate credential ID: %w", err)
	}
	if _, err := io.ReadFull(random, secretBytes); err != nil {
		return GeneratedAPIKey{}, fmt.Errorf("generate credential secret: %w", err)
	}
	encoding := base32.StdEncoding.WithPadding(base32.NoPadding)
	id := strings.ToLower(encoding.EncodeToString(idBytes))
	secret := strings.ToLower(encoding.EncodeToString(secretBytes))
	plaintext := strings.Join([]string{apiKeyPrefix, environment, id, secret}, "_")

	pepperID, pepper := peppers.Active()
	hash, err := hashAPIKeySecret(random, secret, pepperID, pepper)
	if err != nil {
		return GeneratedAPIKey{}, err
	}
	credential.ID = id
	credential.KeyPrefix = strings.Join([]string{apiKeyPrefix, environment, id}, "_")
	credential.SecretHash = hash
	return GeneratedAPIKey{Plaintext: plaintext, Credential: credential}, nil
}

type APIKeyAuthenticator struct {
	Store   APIKeyStore
	Peppers PepperSet
	Now     func() time.Time
}

// Authenticate resolves a plaintext API key to its principal. It returns
// ErrInvalidAPIKey, ErrCredentialNotFound, ErrCredentialRevoked, or
// ErrCredentialExpired when the key itself is not acceptable. Any other error
// means that the key could not be checked: callers must report the service as
// unavailable, not the key as wrong.
func (a APIKeyAuthenticator) Authenticate(ctx context.Context, plaintext string) (Principal, error) {
	if a.Store == nil {
		return Principal{}, errors.New("API key store is not configured")
	}
	if err := a.Peppers.Validate(); err != nil {
		return Principal{}, err
	}
	parsed, err := ParseAPIKey(plaintext)
	if err != nil {
		return Principal{}, err
	}
	credential, err := a.Store.LookupAPIKey(ctx, parsed.CredentialID)
	if err != nil {
		return Principal{}, err
	}
	if credential.ID != parsed.CredentialID || credential.ProjectID == "" || credential.PrincipalID == "" {
		return Principal{}, ErrCredentialNotFound
	}
	if credential.KeyPrefix != strings.Join([]string{apiKeyPrefix, parsed.Environment, parsed.CredentialID}, "_") {
		return Principal{}, ErrInvalidAPIKey
	}
	// The key prefix is not secret. Check the secret first, so that only its
	// holder learns whether the credential is revoked or expired.
	if err := verifyAPIKeySecret(parsed.Secret, credential.SecretHash, a.Peppers); err != nil {
		return Principal{}, err
	}
	if credential.RevokedAt != nil {
		return Principal{}, ErrCredentialRevoked
	}
	now := time.Now().UTC()
	if a.Now != nil {
		now = a.Now().UTC()
	}
	if credential.ExpiresAt != nil && !now.Before(credential.ExpiresAt.UTC()) {
		return Principal{}, ErrCredentialExpired
	}
	return Principal{
		ID:              credential.PrincipalID,
		OrganizationID:  credential.OrganizationID,
		ProjectID:       credential.ProjectID,
		Kind:            PrincipalServiceAccount,
		CredentialID:    credential.ID,
		TokenSource:     "api_key",
		Roles:           append([]string(nil), credential.Roles...),
		Actions:         append([]Action(nil), credential.Actions...),
		AuthenticatedAt: now,
	}, nil
}

// RecordCredentialUsed updates safe credential lifecycle metadata after a
// successful secret verification. Authentication stores that do not implement
// lifecycle writes may omit it (for example, focused unit-test stores).
func (a APIKeyAuthenticator) RecordCredentialUsed(ctx context.Context, principal Principal) error {
	usageStore, ok := a.Store.(APIKeyUsageStore)
	if !ok {
		return nil
	}
	return usageStore.UpdateAPIKeyLastUsed(ctx, principal.ProjectID, principal.CredentialID)
}

type ParsedAPIKey struct {
	Environment  string
	CredentialID string
	Secret       string
}

func ParseAPIKey(plaintext string) (ParsedAPIKey, error) {
	parts := strings.Split(plaintext, "_")
	if len(parts) != 4 || parts[0] != apiKeyPrefix {
		return ParsedAPIKey{}, ErrInvalidAPIKey
	}
	if !validAPIKeyComponent(parts[1]) || !ValidCredentialID(parts[2]) || !validBase32Component(parts[3], 52) {
		return ParsedAPIKey{}, ErrInvalidAPIKey
	}
	return ParsedAPIKey{Environment: parts[1], CredentialID: parts[2], Secret: parts[3]}, nil
}

func hashAPIKeySecret(random io.Reader, secret, pepperID string, pepper []byte) (string, error) {
	salt := make([]byte, apiKeySaltBytes)
	if _, err := io.ReadFull(random, salt); err != nil {
		return "", fmt.Errorf("generate credential salt: %w", err)
	}
	digest := apiKeyMAC(pepper, salt, secret)
	return strings.Join([]string{
		apiKeyHashScheme,
		apiKeyHashVersion,
		pepperID,
		base64.RawURLEncoding.EncodeToString(salt),
		base64.RawURLEncoding.EncodeToString(digest),
	}, apiKeyHashSeparator), nil
}

// verifyAPIKeySecret returns ErrInvalidAPIKey only when the secret does not
// match. A stored hash that cannot be evaluated is a server fault.
func verifyAPIKeySecret(secret, encoded string, peppers PepperSet) error {
	parts := strings.Split(encoded, apiKeyHashSeparator)
	if len(parts) != 5 || parts[0] != apiKeyHashScheme || parts[1] != apiKeyHashVersion {
		return errMalformedKeyHash
	}
	pepper, ok := peppers.Values[parts[2]]
	if !ok || len(pepper) < minimumPepperBytes {
		return fmt.Errorf("%w: a stored credential uses pepper %q, which is not configured", ErrInvalidPepperConfig, parts[2])
	}
	salt, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil || len(salt) != apiKeySaltBytes {
		return errMalformedKeyHash
	}
	want, err := base64.RawURLEncoding.DecodeString(parts[4])
	if err != nil || len(want) != sha256.Size {
		return errMalformedKeyHash
	}
	got := apiKeyMAC(pepper, salt, secret)
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrInvalidAPIKey
	}
	return nil
}

func apiKeyMAC(pepper, salt []byte, secret string) []byte {
	mac := hmac.New(sha256.New, pepper)
	_, _ = mac.Write([]byte(apiKeyHashScheme))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(salt)
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(secret))
	return mac.Sum(nil)
}

func validAPIKeyComponent(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') {
			return false
		}
	}
	return true
}

// ValidCredentialID reports whether an API key can have this ID.
func ValidCredentialID(id string) bool { return validBase32Component(id, 16) }

func validBase32Component(value string, exactLength int) bool {
	if len(value) != exactLength {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < '2' || char > '7') {
			return false
		}
	}
	return true
}
