package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	durablebudget "github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
)

const (
	hardBudgetAdmissionContextKey = "polaris.hard_budget_admission"
	hardBudgetTimeout             = 5 * time.Second
)

// HardBudgetRepository reserves money before a provider is called and charges
// what was spent afterwards.
type HardBudgetRepository interface {
	HasActivePolicy(ctx context.Context, organizationID, projectID string) (bool, error)
	Reserve(ctx context.Context, command durablebudget.ReserveCommand) (durablebudget.Reservation, error)
	MarkDispatched(ctx context.Context, projectID, reservationID string) (durablebudget.Reservation, error)
	Settle(ctx context.Context, projectID, reservationID string, actualNanos int64) (durablebudget.Reservation, error)
	Release(ctx context.Context, projectID, reservationID string) (durablebudget.Reservation, error)
}

// HardBudgetHold is the money that a request has reserved.
type HardBudgetHold struct {
	OrganizationID string
	ProjectID      string
	ReservationID  string
	AmountNanos    int64
	Basis          string
}

// basisEstimate marks a hold that was computed from the request, not configured.
const basisEstimate = "request_estimate"

// Estimated reports whether the hold covers what the request can cost at the
// prices of the model. Otherwise some price is unknown, and so is the real cost.
func (hold HardBudgetHold) Estimated() bool { return hold.Basis == basisEstimate }

type hardBudgetAdmission struct {
	config     config.AdmissionConfig
	prices     pricing.Estimator
	auth       AuthContext
	requestID  string
	operation  string
	repository HardBudgetRepository
	recorder   *metrics.Recorder
	audit      *store.AsyncAuditLogger
	logger     *slog.Logger

	admitted bool
	hold     *HardBudgetHold
	deferred bool // somebody else settles the hold

	mu         sync.Mutex // several attempts can begin at the same time
	dispatched bool
}

func newHardBudgetAdmission(c *gin.Context, snapshot *gwruntime.Snapshot, repository HardBudgetRepository, operation string) (*hardBudgetAdmission, error) {
	// A nil *Repository inside the interface does not compare equal to nil.
	if concrete, ok := repository.(*durablebudget.Repository); repository == nil || ok && concrete == nil {
		return nil, budgetUnavailableError()
	}
	auth := GetAuthContext(c)
	if auth.OrganizationID == "" || auth.ProjectID == "" {
		return nil, budgetUnavailableError()
	}
	return &hardBudgetAdmission{
		config:     snapshot.Config.ControlPlane.Admission,
		prices:     snapshot.Pricing,
		auth:       auth,
		requestID:  GetRequestID(c),
		operation:  operation,
		repository: repository,
	}, nil
}

func currentAdmission(c *gin.Context) *hardBudgetAdmission {
	value, _ := c.Get(hardBudgetAdmissionContextKey)
	admission, _ := value.(*hardBudgetAdmission)
	return admission
}

// budgetContext lets a statement end when the caller leaves in the middle of it. Otherwise
// nobody would know whether it was carried out, and money could stay reserved or be charged
// although no provider was called.
func budgetContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), hardBudgetTimeout)
}

// CurrentHardBudgetHold returns what the request has reserved, if anything.
func CurrentHardBudgetHold(c *gin.Context) (HardBudgetHold, bool) {
	admission := currentAdmission(c)
	if admission == nil || admission.hold == nil {
		return HardBudgetHold{}, false
	}
	return *admission.hold, true
}

// DeferHardBudgetSettlement leaves the hold to a session or job that outlives
// the request.
func DeferHardBudgetSettlement(c *gin.Context) bool {
	admission := currentAdmission(c)
	if admission == nil || admission.hold == nil {
		return false
	}
	admission.deferred = true
	return true
}

// AdmitHardBudget reserves the most that the request can cost. It has to be
// called after the model is known and before the provider is called. Estimates add
// up, because a failover or a hedge can make every one of them billable. If they
// are not complete or a price is unknown, the configured reservation of the
// operation is held instead, and if every model is free, nothing is. Only the
// first call for a request has an effect.
func AdmitHardBudget(c *gin.Context, complete bool, estimates ...pricing.EstimateRequest) error {
	admission := currentAdmission(c)
	if admission == nil || admission.admitted {
		return nil
	}
	ctx, span := obs.StartInternalSpan(c.Request.Context(), "budget.reserve", attribute.String("polaris.project_id", admission.auth.ProjectID))
	defer span.End()
	err := admission.reserve(ctx, complete, estimates)
	if err != nil {
		obs.RecordSpanError(span, err)
	}
	return err
}

func (admission *hardBudgetAdmission) reserve(ctx context.Context, complete bool, estimates []pricing.EstimateRequest) error {
	ctx, cancel := budgetContext(ctx)
	defer cancel()
	amount, basis := admission.reservationAmount(complete, estimates)
	switch {
	case amount == 0 && basis == basisEstimate:
		admission.admitted = true
		return nil
	case amount <= 0:
		return admission.refuseWithoutCeiling(ctx)
	}
	reservation, err := admission.repository.Reserve(ctx, durablebudget.ReserveCommand{
		ID:             uuid.New().String(),
		OrganizationID: admission.auth.OrganizationID,
		ProjectID:      admission.auth.ProjectID,
		AmountNanos:    amount,
		HoldDuration:   admission.config.HoldDuration,
	})
	switch {
	case errors.Is(err, durablebudget.ErrNoActivePolicy):
		admission.admitted = true
		return nil
	case errors.Is(err, durablebudget.ErrBudgetExceeded):
		admission.recorder.IncBudgetDenial(admission.operation)
		admission.report("budget.denied", map[string]any{
			"operation": admission.operation, "reservation_nanos": amount, "reservation_basis": basis,
		})
		return apierror.NewError(http.StatusTooManyRequests, "budget_exceeded", "budget_exceeded", "", "Project hard budget has insufficient available funds for this operation.")
	case err != nil:
		return admission.unavailable(err)
	}
	admission.admitted = true
	admission.hold = &HardBudgetHold{
		OrganizationID: admission.auth.OrganizationID,
		ProjectID:      admission.auth.ProjectID,
		ReservationID:  reservation.ID,
		AmountNanos:    amount,
		Basis:          basis,
	}
	return nil
}

func (admission *hardBudgetAdmission) reservationAmount(complete bool, estimates []pricing.EstimateRequest) (int64, string) {
	if complete {
		if amount, priced := sumEstimates(admission.prices, estimates); priced {
			return amount, basisEstimate
		}
	}
	if configured := admission.config.OperationReservations[admission.operation]; configured > 0 {
		return configured, "operation_fallback"
	}
	return admission.config.DefaultReservationNanos, "default_fallback"
}

// refuseWithoutCeiling stops an operation that has neither an estimate nor a
// configured ceiling, unless the project has no budget to protect.
func (admission *hardBudgetAdmission) refuseWithoutCeiling(ctx context.Context) error {
	limited, err := admission.repository.HasActivePolicy(ctx, admission.auth.OrganizationID, admission.auth.ProjectID)
	if err != nil {
		return admission.unavailable(err)
	}
	if limited {
		return apierror.NewError(http.StatusServiceUnavailable, "internal_error", "budget_reservation_unconfigured", "", "This operation has no hard-budget reservation ceiling.")
	}
	admission.admitted = true
	return nil
}

func (admission *hardBudgetAdmission) unavailable(err error) error {
	admission.logger.Error("hard budget reservation failed", "project_id", admission.auth.ProjectID, "operation", admission.operation, "error", err)
	return budgetUnavailableError()
}

// sumEstimates adds up the estimates. Of those that share an admission group only
// the highest counts, because they exclude each other. It fails if the price table
// lacks something.
func sumEstimates(prices pricing.Estimator, estimates []pricing.EstimateRequest) (int64, bool) {
	if len(estimates) == 0 {
		return 0, false
	}
	var total int64
	add := func(nanos int64) { total += min(nanos, math.MaxInt64-total) }
	groups := make(map[string]int64)
	for _, estimate := range estimates {
		cost := prices.Estimate(estimate)
		if cost.Source != pricing.SourceTable {
			return 0, false
		}
		if estimate.AdmissionGroup == "" {
			add(cost.TotalNanos)
		} else {
			groups[estimate.AdmissionGroup] = max(groups[estimate.AdmissionGroup], cost.TotalNanos)
		}
	}
	for _, highest := range groups {
		add(highest)
	}
	return total, true
}

// MarkHardBudgetDispatched is HardBudgetDispatch for a handler that calls one
// provider.
func MarkHardBudgetDispatched(c *gin.Context) error {
	return HardBudgetDispatch(c)(c.Request.Context())
}

// HardBudgetDispatch returns the function that records durably that work which
// costs money may begin. If it fails, no provider may be called. Without the
// record the hold of a request is released, with it the request is charged, and
// if nobody learns how it ended, it is charged the whole hold.
//
// The function does not use c, so attempts that outlive the handler may call it.
func HardBudgetDispatch(c *gin.Context) func(context.Context) error {
	admission := currentAdmission(c)
	if admission == nil || admission.hold == nil {
		return func(context.Context) error { return nil }
	}
	return admission.markDispatched
}

func (admission *hardBudgetAdmission) markDispatched(ctx context.Context) error {
	admission.mu.Lock()
	defer admission.mu.Unlock()
	if admission.dispatched {
		return nil
	}
	ctx, cancel := budgetContext(ctx)
	defer cancel()
	if _, err := admission.repository.MarkDispatched(ctx, admission.hold.ProjectID, admission.hold.ReservationID); err != nil {
		admission.logger.Error("hard budget dispatch mark failed", "project_id", admission.hold.ProjectID, "reservation_id", admission.hold.ReservationID, "error", err)
		return apierror.NewError(http.StatusServiceUnavailable, "internal_error", "budget_dispatch_failed", "", "The request could not be durably marked before provider dispatch.")
	}
	admission.dispatched = true
	return nil
}

// finish releases the hold of a request that was never meant to reach a provider
// and settles every other one.
func (admission *hardBudgetAdmission) finish(c *gin.Context) {
	hold := admission.hold
	if hold == nil || admission.deferred {
		return
	}
	ctx, cancel := budgetContext(c.Request.Context())
	defer cancel()
	admission.mu.Lock()
	dispatched := admission.dispatched
	admission.mu.Unlock()
	if !dispatched {
		_, err := admission.repository.Release(ctx, hold.ProjectID, hold.ReservationID)
		if errors.Is(err, durablebudget.ErrConflict) {
			// The mark was stored but its answer lost, so no provider was called.
			_, err = admission.repository.Settle(ctx, hold.ProjectID, hold.ReservationID, 0)
		}
		if err != nil {
			admission.logger.Error("hard budget release failed", "project_id", hold.ProjectID, "reservation_id", hold.ReservationID, "error", err)
		}
		return
	}

	outcome, _ := GetRequestOutcome(c)
	cost, known := admission.actualCost(outcome)
	details := map[string]any{
		"operation": admission.operation, "model": outcome.Model, "reserved_nanos": hold.AmountNanos, "reservation_basis": hold.Basis,
		"cost_nanos": cost.TotalNanos, "cost_source": cost.Source, "unpriced": cost.Unpriced,
	}
	charge := cost.TotalNanos
	if !known {
		charge = max(charge, hold.AmountNanos)
		level := slog.LevelWarn
		if errors.Is(c.Request.Context().Err(), context.Canceled) {
			level = slog.LevelInfo // Callers stop answers all the time.
		}
		admission.log(level, "the cost of a request is not known; its whole reservation was charged", details)
		admission.report("budget.reservation_consumed", details)
	}
	if charge > hold.AmountNanos {
		admission.log(slog.LevelWarn, "a request cost more than it had reserved; raise the reservation of its operation", details)
		admission.report("budget.reservation_exceeded", details)
	}
	if _, err := admission.repository.Settle(ctx, hold.ProjectID, hold.ReservationID, charge); err != nil {
		admission.logger.Error("hard budget settlement failed", "project_id", hold.ProjectID, "reservation_id", hold.ReservationID, "actual_nanos", charge, "error", err)
		admission.report("budget.settlement_failed", map[string]any{"reservation_id": hold.ReservationID, "actual_nanos": charge})
	}
}

// actualCost returns what a dispatched request costs: nothing if no provider can
// charge for it, and otherwise what its usage costs. That is all of the cost if the
// usage is complete and the price table covers it.
func (admission *hardBudgetAdmission) actualCost(outcome RequestOutcome) (cost pricing.EstimateResult, known bool) {
	if outcome.Exposure != execution.Exposed {
		return pricing.EstimateResult{}, true
	}
	usage := billableUsage(outcome)
	cost = admission.prices.Estimate(usage)
	usage.Model, usage.Tier, usage.Deployment = "", "", ""
	return cost, outcome.UsageComplete && usage != (pricing.EstimateRequest{}) && cost.Source == pricing.SourceTable
}

func (admission *hardBudgetAdmission) log(level slog.Level, message string, details map[string]any) {
	attributes := []any{"project_id", admission.auth.ProjectID}
	for _, name := range slices.Sorted(maps.Keys(details)) {
		attributes = append(attributes, name, details[name])
	}
	admission.logger.Log(context.Background(), level, message, attributes...)
}

func (admission *hardBudgetAdmission) report(kind string, metadata map[string]any) {
	if admission.audit == nil {
		return
	}
	payload, _ := json.Marshal(metadata)
	admission.audit.Log(store.AuditEvent{
		OrganizationID: admission.auth.OrganizationID,
		ProjectID:      admission.auth.ProjectID,
		RequestID:      admission.requestID,
		ActorKeyID:     admission.auth.KeyID,
		Kind:           kind,
		ResourceType:   "hard_budget",
		ResourceID:     admission.auth.ProjectID,
		MetadataJSON:   string(payload),
		CreatedAt:      time.Now().UTC(),
	})
}
