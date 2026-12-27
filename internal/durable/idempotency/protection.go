package idempotency

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/JiaCheng2004/Polaris/internal/identity"
)

// ProtectResult encrypts a replay body with a key derived from the active,
// rotatable API-key pepper. Domain separation prevents the derived material
// from being usable as an API-key verifier key.
func ProtectResult(random io.Reader, peppers identity.PepperSet, claim Claim, result Result) (Result, error) {
	if err := result.validate(); err != nil {
		return Result{}, err
	}
	if result.BodyEncoding != "" {
		return Result{}, errors.New("idempotency result is already protected")
	}
	if err := peppers.Validate(); err != nil {
		return Result{}, err
	}
	if random == nil {
		random = rand.Reader
	}
	keyID, pepper := peppers.Active()
	derivedKey := deriveResponseKey(pepper, claim)
	block, err := aes.NewCipher(derivedKey)
	clear(derivedKey)
	if err != nil {
		return Result{}, fmt.Errorf("create idempotency response cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return Result{}, fmt.Errorf("create idempotency response AEAD: %w", err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(random, nonce); err != nil {
		return Result{}, fmt.Errorf("generate idempotency response nonce: %w", err)
	}
	result.Body = aead.Seal(nil, nonce, result.Body, responseAAD(claim, result.Status))
	result.BodyEncoding = BodyEncodingAES256GCMV1
	result.BodyKeyID = keyID
	result.BodyNonce = nonce
	if err := result.validate(); err != nil {
		return Result{}, err
	}
	return result, nil
}

// OpenResult decrypts a protected replay result. An unprotected result passes
// through unchanged.
func OpenResult(peppers identity.PepperSet, claim Claim, result Result) (Result, error) {
	if err := result.validate(); err != nil {
		return Result{}, err
	}
	if result.BodyEncoding == "" {
		return result, nil
	}
	pepper, ok := peppers.Values[result.BodyKeyID]
	if !ok {
		return Result{}, fmt.Errorf("idempotency response key %q is unavailable", result.BodyKeyID)
	}
	derivedKey := deriveResponseKey(pepper, claim)
	block, err := aes.NewCipher(derivedKey)
	clear(derivedKey)
	if err != nil {
		return Result{}, fmt.Errorf("create idempotency response cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return Result{}, fmt.Errorf("create idempotency response AEAD: %w", err)
	}
	plaintext, err := aead.Open(nil, result.BodyNonce, result.Body, responseAAD(claim, result.Status))
	if err != nil {
		return Result{}, errors.New("decrypt idempotency response")
	}
	result.Body = plaintext
	result.BodyEncoding = ""
	result.BodyKeyID = ""
	result.BodyNonce = nil
	return result, nil
}

func deriveResponseKey(pepper []byte, claim Claim) []byte {
	mac := hmac.New(sha256.New, pepper)
	_, _ = mac.Write([]byte("polaris/idempotency-response/aes-256-gcm/v1"))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(claim.Record.ProjectID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(claim.Record.Operation))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(claim.KeyHash[:])
	return mac.Sum(nil)
}

func responseAAD(claim Claim, status int) []byte {
	hash := sha256.New()
	_, _ = hash.Write([]byte("polaris/idempotency-response/aad/v1"))
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write([]byte(claim.Record.ID))
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write(claim.InputHash[:])
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write(strconv.AppendInt(nil, int64(status), 10))
	return hash.Sum(nil)
}
