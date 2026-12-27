package client

import (
	"fmt"
	"strings"
	"unicode"
	"uuid"
)

const maxIdempotencyKeyBytes = 255

// idempotencyKey checks the caller's key, or creates one if there is none. Every
// error of the request carries the key, so that the caller can send the same
// request again.
func idempotencyKey(value string) (string, error) {
	if value == "" {
		return uuid.New().String(), nil
	}
	key := strings.TrimSpace(value)
	switch {
	case key == "":
		return "", fmt.Errorf("idempotency key must not be blank")
	case len(key) > maxIdempotencyKeyBytes:
		return "", fmt.Errorf("idempotency key must not exceed %d bytes", maxIdempotencyKeyBytes)
	case strings.ContainsFunc(key, unicode.IsControl):
		return "", fmt.Errorf("idempotency key must not contain control characters")
	default:
		return key, nil
	}
}
