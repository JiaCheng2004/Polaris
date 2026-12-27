package realtime

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	durablebudget "github.com/JiaCheng2004/Polaris/internal/durable/budget"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
)

// recordTimeout limits how long the database may take to store something.
const recordTimeout = 5 * time.Second

// Sessions records the sessions of projects, so that a secret works only once on
// all replicas together, and settles their reservations when they end.
type Sessions interface {
	Issue(ctx context.Context, claims durablesession.Claims) (durablesession.Record, error)
	Claim(ctx context.Context, claims durablesession.Claims) (durablesession.Claim, error)
	FailPreConnect(ctx context.Context, claim durablesession.Claim) (durablesession.Record, error)
	FailAfterConnect(ctx context.Context, claim durablesession.Claim, actualNanos int64) (durablesession.Record, error)
	Complete(ctx context.Context, claim durablesession.Claim, actualNanos int64) (durablesession.Record, error)
}

// Budgets are the hard budgets of projects.
type Budgets interface {
	MarkDispatched(ctx context.Context, projectID, reservationID string) (durablebudget.Reservation, error)
	Charge(ctx context.Context, id, organizationID, projectID string, nanos int64) error
}

// register records a new session, so that it can be claimed.
func (h *Handler) register(ctx context.Context, claims durablesession.Claims) error {
	if h.deps.Sessions == nil {
		return sessionsUnavailable()
	}
	if _, err := h.deps.Sessions.Issue(ctx, claims); err != nil {
		return endpoint.StoreError(ctx, err)
	}
	return nil
}

// recording returns a context for a statement that must not stop halfway when the
// caller hangs up.
func recording(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
}

// claim uses up the secret of a session.
func (h *Handler) claim(ctx context.Context, claims durablesession.Claims) (*account, error) {
	if h.deps.Sessions == nil {
		return nil, sessionsUnavailable()
	}
	ctx, cancel := recording(ctx)
	defer cancel()
	claim, err := h.deps.Sessions.Claim(ctx, claims)
	if err == nil {
		return &account{sessions: h.deps.Sessions, budgets: h.deps.Budgets, metrics: h.deps.Metrics, claims: claims, claim: claim}, nil
	}
	for _, refusal := range []error{
		durablesession.ErrNotFound, durablesession.ErrConflict, durablesession.ErrAlreadyClaimed,
		durablesession.ErrExpired, durablesession.ErrInvalid,
	} {
		if errors.Is(err, refusal) {
			return nil, sessionNotFound()
		}
	}
	return nil, apierror.StoreUnavailable(err)
}

func sessionsUnavailable() error {
	return apierror.NewError(http.StatusServiceUnavailable, "internal_error", "session_authority_unavailable", "", "Durable session authority is unavailable.")
}

// account is a claimed session in the records of its project. Sessions of callers
// without a project have none: all methods accept a nil account.
type account struct {
	sessions Sessions
	budgets  Budgets
	metrics  *metrics.Recorder
	claims   durablesession.Claims
	claim    durablesession.Claim
	charge   string // the ID of a charge of which nobody knows whether it was booked
}

// limited reports whether the project has a budget that the session draws from.
func (a *account) limited() bool {
	return a != nil && a.claims.BudgetReservationID != ""
}

// dispatch records that the provider is about to be called.
func (a *account) dispatch(ctx context.Context) error {
	if !a.limited() {
		return nil
	}
	if a.budgets == nil {
		return budgetsUnavailable()
	}
	ctx, cancel := recording(ctx)
	defer cancel()
	if _, err := a.budgets.MarkDispatched(ctx, a.claims.ProjectID, a.claims.BudgetReservationID); err != nil {
		slog.ErrorContext(ctx, "realtime budget dispatch mark failed", "project_id", a.claims.ProjectID, "reservation_id", a.claims.BudgetReservationID, "error", err)
		return apierror.NewError(http.StatusServiceUnavailable, "internal_error", "budget_dispatch_failed", "", "The session could not be durably marked before provider dispatch.")
	}
	return nil
}

// pay takes money from the budget that the session has spent, in addition to its
// reservation. It does not stop halfway if the session ends. If it fails for an unknown
// reason, the next call for the same amount finds out whether it is booked already.
func (a *account) pay(ctx context.Context, nanos int64) error {
	ctx, cancel := recording(ctx)
	defer cancel()
	id := cmp.Or(a.charge, uuid.New().String())
	a.charge = ""
	err := a.budgets.Charge(ctx, id, a.claims.OrganizationID, a.claims.ProjectID, nanos)
	switch {
	case err == nil, errors.Is(err, durablebudget.ErrNoActivePolicy):
		return nil
	case errors.Is(err, durablebudget.ErrBudgetExceeded):
		a.metrics.IncBudgetDenial("realtime")
		return apierror.NewError(http.StatusTooManyRequests, "budget_exceeded", "budget_exceeded", "", "Project hard budget has insufficient available funds for this operation.")
	default:
		a.charge = id
		slog.ErrorContext(ctx, "realtime usage was not charged", "project_id", a.claims.ProjectID, "nanos", nanos, "error", err)
		return budgetsUnavailable()
	}
}

func budgetsUnavailable() error {
	return apierror.NewError(http.StatusServiceUnavailable, "internal_error", "budget_authority_unavailable", "", "Hard-budget admission is unavailable.")
}

// close ends the session and settles its reservation. Without books, the provider
// was never asked for anything.
func (a *account) close(ctx context.Context, books *ledger, connected bool) {
	if a == nil {
		return
	}
	if a.charge != "" {
		if due := books.unpaid(); a.pay(ctx, due) == nil {
			books.paid(due)
		}
	}
	ctx, cancel := recording(ctx)
	defer cancel()
	var nanos int64
	var err error
	switch {
	case books == nil:
		_, err = a.sessions.FailPreConnect(ctx, a.claim)
	case !connected:
		nanos = books.final(a.claims.BudgetReservationNanos)
		_, err = a.sessions.FailAfterConnect(ctx, a.claim, nanos)
	default:
		nanos = books.final(a.claims.BudgetReservationNanos)
		_, err = a.sessions.Complete(ctx, a.claim, nanos)
	}
	if err != nil {
		slog.ErrorContext(ctx, "realtime session was not settled", "project_id", a.claims.ProjectID, "jti", a.claim.JTI, "nanos", nanos, "error", err)
	}
}
