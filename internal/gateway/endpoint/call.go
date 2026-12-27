package endpoint

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
)

// Budget is the most that a call can cost.
type Budget struct {
	Complete  bool // the estimates cover everything that the provider can charge
	Estimates []pricing.EstimateRequest
}

// Estimate returns the start of an estimate, which says at what price the model is
// charged.
func Estimate(model provider.Model) pricing.EstimateRequest {
	return pricing.EstimateRequest{Model: model.ID, Tier: model.PricingTier, Deployment: model.PricingDeployment}
}

// UpTo returns a budget that covers everything the provider can charge.
func UpTo(estimates ...pricing.EstimateRequest) Budget {
	return Budget{Complete: true, Estimates: estimates}
}

// Call makes the one provider call of a request. It reserves the budget, records
// durably that the call is about to happen, and reports the outcome. For a
// successful call measure adds what the provider charges for.
func Call[T any](c *gin.Context, deps Deps, model provider.Model, budget Budget, invoke func(context.Context) (T, error), measure func(T, *middleware.RequestOutcome)) (T, error) {
	var none T
	if err := middleware.AdmitHardBudget(c, budget.Complete, budget.Estimates...); err != nil {
		return none, err
	}
	if err := middleware.MarkHardBudgetDispatched(c); err != nil {
		return none, err
	}
	return Dispatch(c.Request.Context(), c, deps, model, invoke, measure)
}

// Dispatch is the second half of Call, for a request that has a budget already. The
// call goes on after the caller has left if ctx does.
func Dispatch[T any](ctx context.Context, c *gin.Context, deps Deps, model provider.Model, invoke func(context.Context) (T, error), measure func(T, *middleware.RequestOutcome)) (T, error) {
	var none T
	outcome := middleware.RequestOutcome{
		Model: model.ID, Provider: model.Provider, Modality: model.Modality,
		StatusCode: http.StatusInternalServerError, ErrorType: "internal_error",
	}
	middleware.SetRequestOutcome(c, outcome) // for the reports, in case the adapter panics
	var calls execution.Calls
	start := time.Now()
	result, err := invoke(calls.Follow(execution.WithModel(ctx, model.ID)))
	outcome.ProviderLatencyMs = int(time.Since(start).Milliseconds())
	if err != nil {
		apiErr := deps.Failed(ctx, model.Provider, err)
		outcome.StatusCode, outcome.ErrorType, outcome.Exposure = apiErr.Status, apiErr.Type, calls.Exposure()
		middleware.SetRequestOutcome(c, outcome)
		return none, apiErr
	}
	outcome.StatusCode, outcome.ErrorType = http.StatusOK, ""
	measure(result, &outcome)
	outcome.UsageComplete = outcome.UsageComplete && !calls.Lost()
	middleware.SetRequestOutcome(c, outcome)
	return result, nil
}

// Failed returns the canonical form of an error from an adapter, like CallError, and
// counts it as one of the provider unless the caller has left.
func (deps Deps) Failed(ctx context.Context, providerName string, err error) *apierror.APIError {
	apiErr := CallError(ctx, providerName, err)
	if apiErr.Type != apierror.ClientDisconnected {
		deps.Metrics.IncProviderError(providerName, apiErr.Type)
	}
	return apiErr
}

// CallError returns the canonical form of an error from an adapter. The context
// has to be that of the request: when the caller hangs up, every call for them
// fails, which says nothing about the provider.
func CallError(ctx context.Context, providerName string, err error) *apierror.APIError {
	if errors.Is(ctx.Err(), context.Canceled) {
		return apierror.Disconnected(err)
	}
	return Canonical(err, apierror.ProviderTransportError(err, providerName))
}
