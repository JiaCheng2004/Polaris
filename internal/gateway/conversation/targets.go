package conversation

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
	"github.com/JiaCheng2004/Polaris/internal/routing"
	"github.com/JiaCheng2004/Polaris/internal/wildcard"
	"github.com/gin-gonic/gin"
)

// target is a model that can serve the request.
type target struct {
	model   provider.Model
	adapter modality.ChatAdapter
}

// plan says which targets to try and how.
type plan struct {
	targets    []target // in the order in which to try them
	resolution provider.Resolution
	hedge      config.HedgeConfig
}

// plan resolves the model of a request and the fallbacks that are configured for
// it. A fallback that the caller may not use, or that lacks something the request
// needs, is left out.
func (h *Handler) plan(c *gin.Context, snapshot *gwruntime.Snapshot, format string, request *modality.ChatRequest) (plan, error) {
	needed := requiredCapabilities(request)
	wanted := endpoint.Selection{
		Endpoint:     strings.ReplaceAll(format, "_", " "),
		Model:        request.Model,
		Routing:      request.Routing,
		Modality:     modality.ModalityChat,
		Capabilities: needed,
		Operation:    manifest.OperationInteractionUnary,
		Features:     endpoint.Features(needed),
	}
	if request.Stream {
		wanted.Operation = manifest.OperationInteractionStream
	}
	adapter, resolution, err := endpoint.Find(c, snapshot, wanted, (*provider.Registry).GetChatAdapter)
	if err != nil {
		return plan{}, err
	}
	first := resolution.Model
	targets := []target{{model: first, adapter: adapter}}

	for _, name := range snapshot.Registry.Fallbacks(resolution) {
		wanted.Model = name
		adapter, fallback, err := endpoint.Find(c, snapshot, wanted, (*provider.Registry).GetChatAdapter)
		known := slices.ContainsFunc(targets, func(t target) bool { return t.model.ID == fallback.Model.ID })
		if err == nil && !known {
			targets = append(targets, target{model: fallback.Model, adapter: adapter})
		}
	}

	exact := resolution.Mode == provider.ModeExact
	targets, err = withinOutputLimit(targets, request.MaxTokens, exact)
	if err != nil {
		return plan{}, err
	}
	// A caller who names one model gets that model first, whatever the strategy.
	if exact {
		return plan{targets: targets, resolution: resolution}, nil
	}
	policy := routePolicy(snapshot.Config.Routing.Policies, first.ID)
	targets = h.ordered(snapshot, request, targets, policy)
	return plan{targets: targets, resolution: resolution, hedge: policy.Hedge}, nil
}

// withinOutputLimit leaves out the targets that cannot write as much as the request
// asks for. If the caller named the first one, that is an error.
func withinOutputLimit(targets []target, maxTokens int, exact bool) ([]target, error) {
	permits := func(t target) bool { return t.model.MaxOutputTokens <= 0 || maxTokens <= t.model.MaxOutputTokens }
	var able []target
	for _, t := range targets {
		if permits(t) {
			able = append(able, t)
		}
	}
	if first := targets[0]; len(able) == 0 || exact && !permits(first) {
		return nil, apierror.InvalidRequest("max_tokens_exceeds_model_limit", "max_tokens",
			fmt.Sprintf("Field 'max_tokens' requests %d tokens, but model %q supports at most %d.", maxTokens, first.model.ID, first.model.MaxOutputTokens))
	}
	return able, nil
}

// routePolicy returns the first policy for the model, or an empty one, which means
// the configured order and no hedging.
func routePolicy(policies []config.RoutePolicy, modelID string) config.RoutePolicy {
	for _, policy := range policies {
		match := policy.Match
		concernsChat := match.Modality == "" || match.Modality == string(modality.ModalityChat)
		if concernsChat && (match.Model == "" || wildcard.Match(match.Model, modelID)) {
			return policy
		}
	}
	return config.RoutePolicy{}
}

// typicalAnswerTokens stands for the length of an answer when prices are compared.
const typicalAnswerTokens = 500

// ordered applies the routing strategy of a policy.
func (h *Handler) ordered(snapshot *gwruntime.Snapshot, request *modality.ChatRequest, targets []target, policy config.RoutePolicy) []target {
	if len(targets) < 2 || policy.Strategy == "" || policy.Strategy == routing.Static {
		return targets
	}
	promptTokens := promptBytes(request) / 4
	candidates := make([]routing.Candidate, len(targets))
	for i, t := range targets {
		estimate := endpoint.Estimate(t.model)
		estimate.InputTokens = promptTokens
		estimate.OutputTokens = min(endpoint.MaxOutputTokens(t.model, request.MaxTokens, typicalAnswerTokens), typicalAnswerTokens)
		price := math.Inf(1)
		if cost := snapshot.Pricing.Estimate(estimate); cost.Source == pricing.SourceTable {
			price = cost.TotalUSD
		}
		health := h.deps.Reliability.Health(t.model.Provider, t.model.ID)
		candidates[i] = routing.Candidate{
			Refused:   health.Refused,
			ErrorRate: health.ErrorRate,
			Latency:   health.Latency,
			Inflight:  health.Inflight,
			Price:     price,
		}
	}
	weights := routing.Weights{Success: policy.Weights.Success, Latency: policy.Weights.Latency, Cost: policy.Weights.Cost}
	order := make([]target, 0, len(targets))
	for _, i := range h.router.Order(targets[0].model.ID, policy.Strategy, candidates, weights) {
		order = append(order, targets[i])
	}
	return order
}
