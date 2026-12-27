package session

import (
	"errors"
	"strings"
	"time"
)

var (
	ErrNotFound       = errors.New("durable session claim not found")
	ErrConflict       = errors.New("durable session claim conflict")
	ErrAlreadyClaimed = errors.New("durable session capability was already claimed")
	ErrExpired        = errors.New("durable session capability expired")
	ErrInvalid        = errors.New("durable session claim is invalid")
)

type Kind string

const (
	KindRealtimeAudio          Kind = "realtime_audio"
	KindStreamingTranscription Kind = "streaming_transcription"
)

func (kind Kind) valid() bool {
	return kind == KindRealtimeAudio || kind == KindStreamingTranscription
}

type State string

const (
	StateIssued    State = "issued"
	StateActive    State = "active"
	StateCompleted State = "completed"
	StateFailed    State = "failed"
	StateExpired   State = "expired"
)

type TerminalAction string

const (
	TerminalReleased TerminalAction = "released"
	TerminalSettled  TerminalAction = "settled"
)

// Claims are the non-secret identity and routing claims embedded in a signed
// session capability. JTI is random capability identity, not the capability
// itself; storing it does not allow a caller to reconstruct or authenticate a
// client secret.
type Claims struct {
	JTI                    string
	Kind                   Kind
	OrganizationID         string
	ProjectID              string
	PrincipalID            string
	CredentialID           string
	Provider               string
	Model                  string
	ProviderRevision       string
	BudgetReservationID    string
	BudgetReservationNanos int64
	ExpiresAt              time.Time
}

func (claims Claims) validate() error {
	if len(claims.JTI) != 48 || !lowerHex(claims.JTI) || !claims.Kind.valid() {
		return ErrInvalid
	}
	for _, value := range []string{
		claims.OrganizationID,
		claims.ProjectID,
		claims.PrincipalID,
		claims.CredentialID,
		claims.Provider,
		claims.Model,
		claims.ProviderRevision,
	} {
		if strings.TrimSpace(value) == "" {
			return ErrInvalid
		}
	}
	if claims.ExpiresAt.IsZero() || !claims.ExpiresAt.After(time.Now().UTC()) {
		return ErrExpired
	}
	if (claims.BudgetReservationID == "") != (claims.BudgetReservationNanos == 0) || claims.BudgetReservationNanos < 0 {
		return ErrInvalid
	}
	return nil
}

func lowerHex(value string) bool {
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

type Claim struct {
	JTI          string
	ProjectID    string
	FencingToken string
}

type Record struct {
	Claims
	State          State
	FencingToken   string
	TerminalAction TerminalAction
	ActualNanos    *int64
	CreatedAt      time.Time
	ActivatedAt    *time.Time
	TerminalAt     *time.Time
	Version        int64
	Replayed       bool
}
