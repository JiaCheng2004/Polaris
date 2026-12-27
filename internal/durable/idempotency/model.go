package idempotency

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
)

const (
	maxResponseBodyBytes       = 64 << 10
	maxProtectedBodyBytes      = maxResponseBodyBytes + 16
	maxResponseHeaderJSONBytes = 8 << 10
	// PostgreSQL measures the headers as jsonb text, which adds up to two spaces
	// for each member.
	jsonbSpacesPerMember    = 2
	BodyEncodingAES256GCMV1 = "aes-256-gcm-v1"
)

var (
	ErrInputConflict = errors.New("idempotency key was already used for different input")
	ErrClaimLost     = errors.New("idempotency claim lost")
	ErrInvalidResult = errors.New("invalid idempotency result")
)

type Outcome string

const (
	OutcomeAcquired      Outcome = "acquired"
	OutcomeReplay        Outcome = "replay"
	OutcomeInProgress    Outcome = "in_progress"
	OutcomeIndeterminate Outcome = "indeterminate"
)

type ClaimCommand struct {
	RecordID      string
	ProjectID     string
	Operation     string
	Key           string
	InputHash     [sha256.Size]byte
	LeaseDuration time.Duration
	Retention     time.Duration
}

func (command ClaimCommand) validate() error {
	if command.RecordID == "" || command.ProjectID == "" || strings.TrimSpace(command.Operation) == "" {
		return errors.New("idempotency record, project, and operation are required")
	}
	if len(command.Operation) > 256 || len(command.Key) == 0 || len(command.Key) > 255 {
		return errors.New("idempotency operation or key has an invalid length")
	}
	if command.LeaseDuration < time.Second {
		return errors.New("idempotency lease must be at least one second")
	}
	if command.InputHash == ([sha256.Size]byte{}) {
		return errors.New("idempotency input hash is required")
	}
	if command.Retention < command.LeaseDuration || command.Retention > 30*24*time.Hour {
		return errors.New("idempotency retention must cover the lease and be at most 30 days")
	}
	return nil
}

func HashInput(input []byte) [sha256.Size]byte {
	return sha256.Sum256(input)
}

type Result struct {
	Status       int
	Headers      json.RawMessage
	Body         []byte
	BodyEncoding string
	BodyKeyID    string
	BodyNonce    []byte
}

func (result Result) validate() error {
	maxBodyBytes := maxResponseBodyBytes
	if result.BodyEncoding == BodyEncodingAES256GCMV1 {
		maxBodyBytes = maxProtectedBodyBytes
	}
	if result.Status < 100 || result.Status > 599 || len(result.Body) > maxBodyBytes {
		return ErrInvalidResult
	}
	if result.BodyEncoding == "" {
		if result.BodyKeyID != "" || len(result.BodyNonce) != 0 {
			return ErrInvalidResult
		}
	} else if result.BodyEncoding != BodyEncodingAES256GCMV1 || strings.TrimSpace(result.BodyKeyID) == "" ||
		len(result.BodyKeyID) > 128 || len(result.BodyNonce) != 12 || len(result.Body) < 16 {
		return ErrInvalidResult
	}
	if len(result.Headers) == 0 {
		return nil
	}
	var headers map[string]string
	if jsonstrict.UnmarshalKnown(result.Headers, &headers) != nil || headers == nil ||
		len(result.Headers)+jsonbSpacesPerMember*len(headers) > maxResponseHeaderJSONBytes {
		return ErrInvalidResult
	}
	return nil
}

type Completion struct {
	Claim  Claim
	Result Result
}

type Record struct {
	ID        string
	ProjectID string
	Operation string
	// ClaimToken proves ownership. It is empty unless the key was acquired.
	ClaimToken string
	// Result is set when an earlier response is replayed.
	Result *Result
}

type Claim struct {
	Outcome   Outcome
	Record    Record
	KeyHash   [sha256.Size]byte
	InputHash [sha256.Size]byte
}
