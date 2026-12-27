package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

// When a key was last used is best-effort telemetry. The limit applies to all
// auth modes together, so that a slow store cannot turn the volume of requests
// into an unbounded number of goroutines.
var credentialTouchSlots = make(chan struct{}, 64)

// touch records in the background that a key was used.
func (a *authenticator) touch(kind string, update func(context.Context) error) {
	select {
	case credentialTouchSlots <- struct{}{}:
	default:
		a.logger.Debug("credential last-used update skipped because the bounded worker pool is full", "credential_kind", kind)
		return
	}
	go func() {
		defer func() { <-credentialTouchSlots }()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err := update(ctx)
		if err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, identity.ErrCredentialNotFound) {
			a.logger.Warn("credential last-used update failed", "credential_kind", kind, "error", err)
		}
	}()
}

// HashAPIKey returns the form in which the evaluation modes store a key.
func HashAPIKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func matchesStoredKeyHash(stored, raw string) bool {
	return HashAPIKey(raw) == strings.TrimSpace(stored)
}

// keyPrefix returns the beginning of a key for logs. It is only a small part of the key,
// so that a short one does not end up there.
func keyPrefix(raw string) string { return raw[:min(len(raw)/4, 8)] }

func projectKeyPrefix(raw string) string {
	parsed, err := identity.ParseAPIKey(raw)
	if err != nil {
		return keyPrefix(raw)
	}
	return strings.Join([]string{"plr", parsed.Environment, parsed.CredentialID}, "_")
}
