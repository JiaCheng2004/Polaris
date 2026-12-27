package config

import "time"

// AuthMode selects how callers authenticate.
type AuthMode string

// The supported authentication modes.
const (
	AuthModeNone        AuthMode = "none"
	AuthModeStatic      AuthMode = "static"
	AuthModeExternal    AuthMode = "external"
	AuthModeVirtualKeys AuthMode = "virtual_keys"
	AuthModeMultiUser   AuthMode = "multi-user"
	AuthModeProject     AuthMode = "project"
)

// Valid reports whether the mode is one of the supported modes.
func (m AuthMode) Valid() bool {
	switch m {
	case AuthModeNone, AuthModeStatic, AuthModeExternal, AuthModeVirtualKeys, AuthModeMultiUser, AuthModeProject:
		return true
	default:
		return false
	}
}

// AuthConfig configures caller authentication.
type AuthConfig struct {
	Mode                  AuthMode           `yaml:"mode"`
	StaticKeys            []StaticKeyConfig  `yaml:"static_keys"`
	External              ExternalAuthConfig `yaml:"external"`
	BootstrapAdminKeyHash string             `yaml:"bootstrap_admin_key_hash"`
	APIKeys               APIKeyAuthConfig   `yaml:"api_keys"`
}

// StaticKeyConfig is one API key of the static mode. Only its hash is stored.
type StaticKeyConfig struct {
	Name          string   `yaml:"name"`
	KeyHash       string   `yaml:"key_hash"`
	RateLimit     string   `yaml:"rate_limit"`
	AllowedModels []string `yaml:"allowed_models"`
}

// ExternalAuthConfig configures trust in an authenticating proxy that signs
// identity headers.
type ExternalAuthConfig struct {
	Provider     string        `yaml:"provider"`
	SharedSecret string        `yaml:"shared_secret"`
	MaxClockSkew time.Duration `yaml:"max_clock_skew"`
}

// APIKeyAuthConfig holds the peppers that key the hashes of stored API keys.
type APIKeyAuthConfig struct {
	ActivePepperID string            `yaml:"active_pepper_id"`
	Peppers        map[string]string `yaml:"peppers"`
}

func defaultAuth() AuthConfig {
	return AuthConfig{
		Mode:       AuthModeNone,
		StaticKeys: []StaticKeyConfig{},
		APIKeys:    APIKeyAuthConfig{Peppers: map[string]string{}},
		External: ExternalAuthConfig{
			Provider:     "signed_headers",
			MaxClockSkew: 60 * time.Second,
		},
	}
}

// SecurityConfig holds process secrets and the test-only transport override.
type SecurityConfig struct {
	TokenSigning KeySetConfig `yaml:"token_signing"`
	// DangerouslyAllowInsecureDependencyTransport permits plaintext PostgreSQL,
	// Valkey, S3, or URL-ingestion transport in a production profile. It exists
	// only for isolated release-smoke/dev topologies and must remain false in a
	// real deployment.
	DangerouslyAllowInsecureDependencyTransport bool `yaml:"dangerously_allow_insecure_dependency_transport"`
}

// KeySetConfig is a ring of secrets. The active key signs new values; the
// others stay until nothing signed with them is in use.
type KeySetConfig struct {
	ActiveKeyID string            `yaml:"active_key_id"`
	Keys        map[string]string `yaml:"keys"`
}

// ControlPlaneConfig configures project administration and admission.
type ControlPlaneConfig struct {
	Enabled   bool            `yaml:"enabled"`
	Admission AdmissionConfig `yaml:"admission"`
}

// AdmissionConfig bounds what a request may reserve from a budget.
type AdmissionConfig struct {
	// DefaultReservationNanos is the conservative fallback ceiling for
	// incomplete or unpriceable requests. Complete requests reserve their
	// resolved, request-aware catalog estimate at the dispatch boundary.
	DefaultReservationNanos int64            `yaml:"default_reservation_nanos"`
	OperationReservations   map[string]int64 `yaml:"operation_reservations"`
	HoldDuration            time.Duration    `yaml:"hold_duration"`
}

func defaultControlPlane() ControlPlaneConfig {
	return ControlPlaneConfig{Admission: AdmissionConfig{
		DefaultReservationNanos: 1_000_000_000,
		OperationReservations:   map[string]int64{},
		HoldDuration:            30 * time.Minute,
	}}
}
