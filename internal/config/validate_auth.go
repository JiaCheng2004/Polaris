package config

import (
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/wildcard"
)

func validateAuth(s section, cfg *Config) {
	auth := cfg.Auth
	s.check(auth.Mode.Valid(), "mode", "%q is invalid", auth.Mode)
	switch auth.Mode {
	case AuthModeNone:
		if !isLoopbackHost(cfg.Server.Host) {
			s.report.warn(join(s.path, "mode"), "is none, so everybody who can reach %s may use the provider accounts of this gateway", cfg.Address())
		}
	case AuthModeStatic:
		s.check(len(auth.StaticKeys) > 0, "static_keys", "must contain at least one key in static mode")
	case AuthModeExternal:
		validateExternalAuth(s.at("external"), auth.External)
	case AuthModeProject:
		s.check(cfg.Deployment.Profile == DeploymentProduction, "mode", "%q requires deployment.profile=production", auth.Mode)
		validateKeyRing(s.at("api_keys"), "active_pepper_id", auth.APIKeys.ActivePepperID, "peppers", auth.APIKeys.Peppers)
	case AuthModeVirtualKeys:
		s.check(auth.BootstrapAdminKeyHash != "", "bootstrap_admin_key_hash", "is required when auth.mode=virtual_keys")
	}
	validateKeyHash(s, "bootstrap_admin_key_hash", auth.BootstrapAdminKeyHash)
	validateStaticKeys(s.at("static_keys"), auth.StaticKeys)
}

func validateExternalAuth(s section, external ExternalAuthConfig) {
	s.oneOf("provider", external.Provider, "signed_headers")
	s.check(external.SharedSecret != "", "shared_secret", "is required when auth.mode=external")
	s.positive("max_clock_skew", int64(external.MaxClockSkew))
}

func validateStaticKeys(s section, keys []StaticKeyConfig) {
	owners := map[string]string{}
	for index, key := range keys {
		s := s.item(index)
		s.check(key.Name != "", "name", "is required")
		s.check(key.KeyHash != "", "key_hash", "is required")
		validateKeyHash(s, "key_hash", key.KeyHash)
		s.check(len(key.AllowedModels) > 0, "allowed_models", "must not be empty")
		for index, pattern := range key.AllowedModels {
			if err := wildcard.Validate(pattern); err != nil {
				s.report.warn(join(s.path, item("allowed_models", index)), "can never match a model: %v", err)
			}
		}
		validateRateLimit(s, "rate_limit", key.RateLimit)
		// A request is looked up by hash, so only the last entry would count.
		if key.KeyHash != "" {
			owner, taken := owners[key.KeyHash]
			s.check(!taken, "key_hash", "is already used by the key %q", owner)
			owners[key.KeyHash] = key.Name
		}
	}
}

// validateKeyHash checks the hash of an API key. A hash that no key can have
// only locks its owner out, so it gives a warning.
func validateKeyHash(s section, key, hash string) {
	if hash == "" {
		return
	}
	hasPrefix := strings.HasPrefix(hash, "sha256:")
	s.check(hasPrefix, key, "must use the sha256: prefix")
	if hasPrefix && !keyHashPattern.MatchString(hash) {
		s.report.warn(join(s.path, key), "can never match a key; expected sha256: and 64 lowercase hexadecimal digits")
	}
}

// validateRateLimit checks an optional rate limit.
func validateRateLimit(s section, key, limit string) {
	if limit == "" {
		return
	}
	if _, _, err := ParseRateLimit(limit); err != nil {
		s.check(false, key, "is invalid: %v", err)
	}
}

func validateTokenSigning(s section, cfg *Config) {
	signing := cfg.Security.TokenSigning
	if cfg.Deployment.Profile == DeploymentProduction || len(signing.Keys) > 0 || signing.ActiveKeyID != "" {
		validateKeyRing(s, "active_key_id", signing.ActiveKeyID, "keys", signing.Keys)
	}
}

// validateKeyRing checks a map of secrets and the id of the one in use.
func validateKeyRing(s section, activeKey, active, ringKey string, ring map[string]string) {
	s.check(active != "", activeKey, "is required")
	s.check(len(ring) > 0, ringKey, "must contain at least one key")
	if _, present := ring[active]; active != "" && len(ring) > 0 {
		s.check(present, activeKey, "names the key %q, which is not present in %s", active, ringKey)
	}
	for id, secret := range ring {
		s.check(id != "", ringKey, "must not contain an empty key id")
		s.check(len(secret) >= 32, join(ringKey, id), "must contain at least 32 bytes")
	}
}

func validateControlPlane(s section, cfg *Config) {
	if cfg.ControlPlane.Enabled {
		switch cfg.Auth.Mode {
		case AuthModeVirtualKeys, AuthModeExternal, AuthModeMultiUser, AuthModeProject:
		default:
			s.check(false, "enabled", "requires authenticated project administration, not auth.mode=%s", cfg.Auth.Mode)
		}
	}
	admission := cfg.ControlPlane.Admission
	s = s.at("admission")
	s.notNegative("default_reservation_nanos", admission.DefaultReservationNanos)
	s.check(admission.HoldDuration >= 0 && admission.HoldDuration <= 24*time.Hour, "hold_duration", "must be between zero and 24h")
	for operation, amount := range admission.OperationReservations {
		key := join("operation_reservations", operation)
		s.check(slices.Contains(admissionOperations, operation), key, "is not a known operation; expected one of %s", strings.Join(admissionOperations, ", "))
		s.check(amount > 0, key, "must be positive")
	}
}

// admissionOperations are the operations that can have a reservation of their
// own.
var admissionOperations = []string{
	"interactions", "chat_completions", "responses", "messages", "embeddings",
	"images", "videos", "voice", "realtime",
}
