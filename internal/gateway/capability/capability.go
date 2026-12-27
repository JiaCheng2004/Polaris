// Package capability signs what the gateway hands to a client and has to recognize
// when it comes back: realtime sessions, video jobs and file downloads.
package capability

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
)

var (
	// ErrInvalid means that the gateway did not issue the token, or not as one of
	// this kind.
	ErrInvalid = errors.New("the token is not valid")
	// ErrExpired means that the token was valid once.
	ErrExpired = errors.New("the token has expired")
	// ErrNoKey means that the configuration has no usable signing key.
	ErrNoKey = errors.New("no signing key is available")
)

// minKeyBytes is the size of the signature, below which a key would weaken it.
const minKeyBytes = sha256.Size

type envelope[T any] struct {
	KeyID     string `json:"k"`
	ExpiresAt int64  `json:"e"`
	Claims    T      `json:"c"`
}

// Ready reports ErrNoKey if Issue would, for use before something starts that needs
// a token in the end.
func Ready(keys config.KeySetConfig) error {
	_, _, err := activeKey(keys)
	return err
}

func activeKey(keys config.KeySetConfig) (id, key string, err error) {
	id = strings.TrimSpace(keys.ActiveKeyID)
	key = keys.Keys[id]
	if len(key) < minKeyBytes {
		return "", "", ErrNoKey
	}
	return id, key, nil
}

// Issue returns a token for the claims. A token begins with its kind, such as
// "flt_". The kind is signed with the claims: otherwise a client could turn a token
// that anybody may see into one that is a secret.
func Issue[T any](keys config.KeySetConfig, kind string, claims T, expiresAt time.Time) (string, error) {
	keyID, key, err := activeKey(keys)
	if err != nil {
		return "", err
	}
	document, err := json.Marshal(envelope[T]{KeyID: keyID, ExpiresAt: expiresAt.Unix(), Claims: claims})
	if err != nil {
		return "", fmt.Errorf("encode the claims of a token: %w", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(document)
	return kind + payload + "." + signature(key, kind, payload), nil
}

// Open returns the claims of a token of the given kind and when it expires.
func Open[T any](keys config.KeySetConfig, kind, token string) (T, time.Time, error) {
	var none T
	signed, ok := strings.CutPrefix(token, kind)
	payload, given, found := strings.Cut(signed, ".")
	if !ok || !found {
		return none, time.Time{}, ErrInvalid
	}
	document, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return none, time.Time{}, ErrInvalid
	}
	// Until the signature is verified, only the key that it needs is read.
	var unverified envelope[json.RawMessage]
	if err := json.Unmarshal(document, &unverified); err != nil {
		return none, time.Time{}, ErrInvalid
	}
	key := keys.Keys[unverified.KeyID]
	if len(key) < minKeyBytes || !hmac.Equal([]byte(given), []byte(signature(key, kind, payload))) {
		return none, time.Time{}, ErrInvalid
	}
	expiresAt := time.Unix(unverified.ExpiresAt, 0)
	if !time.Now().Before(expiresAt) {
		return none, expiresAt, ErrExpired
	}
	var claims T
	if err := json.Unmarshal(unverified.Claims, &claims); err != nil {
		return none, time.Time{}, ErrInvalid
	}
	return claims, expiresAt, nil
}

func signature(key, kind, payload string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(kind + "." + payload)) // no kind has a dot
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
