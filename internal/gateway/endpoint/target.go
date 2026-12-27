// Package endpoint holds what the endpoints that call a provider have in common:
// reading a strict request, choosing a model that the caller may use, and making
// the call within the project's budget.
package endpoint

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
)

// Deps is what the functions of this package need to know about the process.
type Deps struct {
	Runtime *gwruntime.Holder
	Metrics *metrics.Recorder // may be nil
}

// Selection says which model a request asks for and what it demands of it.
type Selection struct {
	Endpoint     string // as errors name it to the caller, for example "embeddings"
	Model        string // a model, alias, family or selector
	Routing      *modality.RoutingOptions
	Modality     modality.Modality
	Capabilities []modality.Capability // that the model must have
	Operation    protocolv1.OperationKey
	Features     []string // that the provider's manifest must declare, besides those of every such operation
}

// Select resolves the model of a request, tells the caller about it in response
// headers, and returns the adapter for it.
func Select[A any](c *gin.Context, deps Deps, wanted Selection, adapter func(*provider.Registry, string) (A, error)) (A, provider.Model, error) {
	var none A
	snapshot, err := Snapshot(c, deps.Runtime)
	if err != nil {
		return none, provider.Model{}, err
	}
	selected, resolution, err := Find(c, snapshot, wanted, adapter)
	if err != nil {
		return none, provider.Model{}, err
	}
	WriteRoutingHeaders(c, resolution)
	return selected, resolution.Model, nil
}

// Find resolves the model for a selection and returns the adapter for it.
func Find[A any](c *gin.Context, snapshot *gwruntime.Snapshot, wanted Selection, adapter func(*provider.Registry, string) (A, error)) (A, provider.Resolution, error) {
	var none A
	resolution, err := Resolve(c, snapshot, wanted)
	if err != nil {
		return none, provider.Resolution{}, err
	}
	found, err := adapter(snapshot.Registry, resolution.Model.ID)
	if err != nil {
		return none, provider.Resolution{}, targetError(err, wanted.Endpoint)
	}
	return found, resolution, nil
}

// Snapshot returns the configuration that applies to the request. It has a
// registry.
func Snapshot(c *gin.Context, runtime *gwruntime.Holder) (*gwruntime.Snapshot, error) {
	snapshot := middleware.RuntimeSnapshot(c, runtime)
	if snapshot == nil || snapshot.Registry == nil {
		return nil, apierror.NewError(http.StatusServiceUnavailable, "internal_error", "registry_unavailable", "model", "Model registry is unavailable.")
	}
	return snapshot, nil
}

// Resolve finds the model for a selection. The caller must be allowed to use it,
// it must have a price if the operator insists on one, and the certification
// policy must admit the operation.
func Resolve(c *gin.Context, snapshot *gwruntime.Snapshot, wanted Selection) (resolution provider.Resolution, err error) {
	_, span := obs.StartInternalSpan(c.Request.Context(), "policy.resolve_model",
		attribute.String("polaris.requested_model", wanted.Model),
		attribute.String("polaris.modality", string(wanted.Modality)),
	)
	defer func() {
		if err != nil {
			obs.RecordSpanError(span, err)
		}
		span.End()
	}()

	if err := validateRouting(wanted.Routing); err != nil {
		return provider.Resolution{}, err
	}
	resolution, err = snapshot.Registry.Resolve(wanted.Model, wanted.Modality, wanted.Routing, wanted.Capabilities...)
	if err != nil {
		return provider.Resolution{}, targetError(err, wanted.Endpoint)
	}
	model := resolution.Model
	auth := middleware.GetAuthContext(c)
	if !auth.AllowsModel(model.ID) {
		return provider.Resolution{}, apierror.NewError(http.StatusForbidden, "permission_error", "model_not_allowed", "model", "API key is not permitted to use this model.")
	}
	if !auth.AllowsModality(wanted.Modality) {
		return provider.Resolution{}, apierror.NewError(http.StatusForbidden, "permission_error", "modality_not_allowed", "model", "API key is not permitted to use this modality.")
	}
	if err := requirePrice(snapshot, model.ID); err != nil {
		return provider.Resolution{}, err
	}
	if err := Admit(snapshot.Registry, model.ID, wanted); err != nil {
		return provider.Resolution{}, err
	}
	span.SetAttributes(attribute.String("polaris.model", model.ID), attribute.String("polaris.provider", model.Provider))
	return resolution, nil
}

// Admit reports whether the certification policy lets a model do what is wanted.
func Admit(registry *provider.Registry, modelID string, wanted Selection) error {
	if err := registry.EnforceOperation(modelID, wanted.Operation, wanted.Features...); err != nil {
		return targetError(err, wanted.Endpoint)
	}
	return nil
}

// Features names capabilities as provider manifests do.
func Features(capabilities []modality.Capability) []string {
	features := make([]string, len(capabilities))
	for index, capability := range capabilities {
		features[index] = string(capability)
	}
	return features
}

func requirePrice(snapshot *gwruntime.Snapshot, modelID string) error {
	if !snapshot.Config.Pricing.FailOnMissing {
		return nil
	}
	if _, priced := snapshot.Pricing.Lookup(modelID); !priced {
		return apierror.NewError(http.StatusBadRequest, "model_not_priced", "model_not_priced", "model", "Requested model does not have a pricing entry.")
	}
	return nil
}

// noSuchModel is also true for a name that is configured but whose provider has no credentials.
const noSuchModel = "No model with this name is available on this gateway. GET /v1/models lists the available ones."

// targetError explains to the caller why the registry has no model for them.
func targetError(err error, endpoint string) error {
	var ineligible *provider.OperationEligibilityError
	switch {
	case errors.As(err, &ineligible):
		return apierror.NewError(http.StatusServiceUnavailable, "provider_error", "provider_operation_ineligible", "model",
			"The selected provider operation is not eligible under the active certification policy.").WithDetails(map[string]any{
			"model":      ineligible.ModelID,
			"provider":   ineligible.Provider,
			"operation":  ineligible.Operation,
			"rejections": ineligible.Rejections,
		})
	case errors.Is(err, provider.ErrUnknownAlias):
		return apierror.NewError(http.StatusNotFound, "model_not_found", "unknown_alias", "model", noSuchModel)
	case errors.Is(err, provider.ErrUnknownModel):
		return apierror.NewError(http.StatusNotFound, "model_not_found", "unknown_model", "model", noSuchModel)
	case errors.Is(err, provider.ErrRouteNotResolved):
		return apierror.InvalidRequest("routing_no_match", "model", "Routing selector did not match any enabled model.")
	case errors.Is(err, provider.ErrModalityMismatch):
		return apierror.InvalidRequest("modality_mismatch", "model", fmt.Sprintf("Requested model does not support the %s endpoint.", endpoint))
	case errors.Is(err, provider.ErrCapabilityMissing):
		return apierror.NewError(http.StatusBadRequest, "capability_not_supported", "capability_missing", "model", fmt.Sprintf("Requested model does not support the required capability for %s.", endpoint))
	case errors.Is(err, provider.ErrAdapterMissing):
		return apierror.NewError(http.StatusBadGateway, "provider_error", "adapter_unavailable", "model", "Requested model is configured but not available in this runtime build.")
	default:
		return err
	}
}

// WriteRoutingHeaders tells the caller which model answers and why.
func WriteRoutingHeaders(c *gin.Context, resolution provider.Resolution) {
	c.Header("X-Polaris-Resolved-Model", resolution.Model.ID)
	c.Header("X-Polaris-Resolved-Provider", resolution.Model.Provider)
	c.Header("X-Polaris-Routing-Mode", resolution.Mode)
}

func validateRouting(routing *modality.RoutingOptions) error {
	if routing == nil {
		return nil
	}
	for _, capability := range routing.Capabilities {
		if !capability.Valid() {
			return apierror.InvalidRequest("invalid_routing_capability", "routing.capabilities", fmt.Sprintf("Routing capability %q is invalid.", capability))
		}
	}
	for _, status := range routing.Statuses {
		if !slices.Contains([]string{"ga", "preview", "experimental"}, strings.TrimSpace(status)) {
			return apierror.InvalidRequest("invalid_routing_status", "routing.statuses", fmt.Sprintf("Routing status %q is invalid.", status))
		}
	}
	for _, class := range routing.VerificationClasses {
		if !slices.Contains([]string{"strict", "opt_in", "skipped"}, strings.TrimSpace(class)) {
			return apierror.InvalidRequest("invalid_routing_verification_class", "routing.verification_classes", fmt.Sprintf("Routing verification class %q is invalid.", class))
		}
	}
	switch strings.TrimSpace(routing.CostTier) {
	case "", modality.CostTierLow, modality.CostTierBalanced, modality.CostTierPremium:
	default:
		return apierror.InvalidRequest("invalid_routing_cost_tier", "routing.cost_tier", "Field 'routing.cost_tier' must be low, balanced, or premium.")
	}
	switch strings.TrimSpace(routing.LatencyTier) {
	case "", modality.LatencyTierFast, modality.LatencyTierBalanced, modality.LatencyTierBestQuality:
	default:
		return apierror.InvalidRequest("invalid_routing_latency_tier", "routing.latency_tier", "Field 'routing.latency_tier' must be fast, balanced, or best_quality.")
	}
	for _, value := range slices.Concat(routing.Providers, routing.ExcludeProviders, routing.Prefer) {
		if strings.TrimSpace(value) == "" {
			return apierror.InvalidRequest("invalid_routing_value", "routing", "Routing values must not contain empty strings.")
		}
	}
	return nil
}

// Offers reports whether an operator's list of what a model supports admits a value.
// A model without a list leaves the decision to the provider.
func Offers(values []string, value string) bool {
	return len(values) == 0 || slices.ContainsFunc(values, func(offered string) bool {
		return strings.EqualFold(strings.TrimSpace(offered), strings.TrimSpace(value))
	})
}

// MaxOutputTokens returns the most tokens that a model can answer with: what the
// request allows, else the limit of the model, else fallback.
func MaxOutputTokens(model provider.Model, requested, fallback int) int {
	return cmp.Or(max(requested, 0), max(model.MaxOutputTokens, 0), fallback)
}
