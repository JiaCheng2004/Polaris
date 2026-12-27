// Package budget enforces hard spending limits for projects. PostgreSQL is the
// authority: an amount is held against every active budget before provider work
// starts, and settled or released afterwards.
package budget

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrNotFound       = errors.New("hard budget resource not found")
	ErrConflict       = errors.New("hard budget conflict")
	ErrWindowChange   = fmt.Errorf("%w: the window of a budget cannot be changed; archive it and create a new one", ErrConflict)
	ErrNoActivePolicy = errors.New("project has no active hard budget")
	ErrBudgetExceeded = errors.New("hard budget exceeded")
	ErrInvalidAmount  = errors.New("hard budget amount must be positive")
	ErrQuotaExceeded  = errors.New("active hard budget quota exceeded")
)

const (
	MaxPolicyNameChars          = 200
	MaxActivePoliciesPerProject = 8
)

type WindowKind string

const (
	WindowDaily    WindowKind = "daily"
	WindowMonthly  WindowKind = "monthly"
	WindowLifetime WindowKind = "lifetime"
)

func (kind WindowKind) Valid() bool {
	return kind == WindowDaily || kind == WindowMonthly || kind == WindowLifetime
}

type Policy struct {
	ID             string
	OrganizationID string
	ProjectID      string
	Name           string
	LimitNanos     int64
	WindowKind     WindowKind
	Version        int64
	CreatedAt      time.Time
	ArchivedAt     *time.Time
}

type PolicyUsage struct {
	Policy         Policy
	WindowStart    time.Time
	WindowEnd      time.Time
	SpentNanos     int64
	ReservedNanos  int64
	RemainingNanos int64
}

func (policy Policy) validate() error {
	if policy.ID == "" || policy.OrganizationID == "" || policy.ProjectID == "" || strings.TrimSpace(policy.Name) == "" {
		return errors.New("budget id, organization, project, and name are required")
	}
	if utf8.RuneCountInString(policy.Name) > MaxPolicyNameChars {
		return fmt.Errorf("budget name must not exceed %d characters", MaxPolicyNameChars)
	}
	if policy.LimitNanos <= 0 {
		return ErrInvalidAmount
	}
	if !policy.WindowKind.Valid() {
		return errors.New("hard budget window kind is invalid")
	}
	return nil
}

type ReservationState string

const (
	ReservationHeld     ReservationState = "held"
	ReservationSettled  ReservationState = "settled"
	ReservationReleased ReservationState = "released"
)

// ReserveCommand holds AmountNanos against every active budget of a project.
// The caller chooses the ID and uses it for all later transitions.
type ReserveCommand struct {
	ID             string
	OrganizationID string
	ProjectID      string
	AmountNanos    int64
	HoldDuration   time.Duration
}

func (command ReserveCommand) validate() error {
	if command.ID == "" || command.OrganizationID == "" || command.ProjectID == "" {
		return errors.New("reservation id, organization, and project are required")
	}
	if command.AmountNanos <= 0 {
		return ErrInvalidAmount
	}
	if command.HoldDuration < time.Second || command.HoldDuration > 24*time.Hour {
		return errors.New("hard budget hold duration must be between one second and 24 hours")
	}
	return nil
}

type Reservation struct {
	ID             string
	OrganizationID string
	ProjectID      string
	State          ReservationState
	RequestedNanos int64
	ActualNanos    *int64
	ExpiresAt      time.Time
	DispatchedAt   *time.Time
	// Replayed reports that an earlier call had already made this transition.
	Replayed bool
}
