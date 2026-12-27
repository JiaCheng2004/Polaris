package conversation

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
)

// priceList is the price in USD of a request to each model.
type priceList map[string]float64

func (list priceList) Estimate(request pricing.EstimateRequest) pricing.EstimateResult {
	return pricing.EstimateResult{TotalUSD: list[request.Model], Source: pricing.SourceTable}
}

func (list priceList) Lookup(string) (pricing.Entry, bool) { return pricing.Entry{}, true }

func TestStrategiesKnowTheModels(t *testing.T) {
	models := []string{"a/one", "b/two", "c/three"}
	var targets []target
	for _, id := range models {
		targets = append(targets, target{model: provider.Model{ID: id, Provider: id[:1]}})
	}
	manager := reliability.NewManager(reliability.Config{Breaker: reliability.BreakerConfig{MinSamples: 1}}, nil)
	h := New(Deps{Reliability: manager})
	snapshot := &gwruntime.Snapshot{Config: &config.Config{}, Pricing: priceList{"a/one": 3, "b/two": 1, "c/three": 2}}
	order := func(strategy string) []string {
		var ids []string
		for _, t := range h.ordered(snapshot, &modality.ChatRequest{}, targets, config.RoutePolicy{Strategy: strategy}) {
			ids = append(ids, t.model.ID)
		}
		return ids
	}
	if got := order("static"); !slices.Equal(got, models) {
		t.Errorf("configured order = %q", got)
	}
	if got, want := order("cost_optimized"), []string{"b/two", "c/three", "a/one"}; !slices.Equal(got, want) {
		t.Errorf("order by price = %q, want %q", got, want)
	}

	admitted, err := manager.Admit("b", "b/two")
	if err != nil {
		t.Fatal(err)
	}
	admitted.Finish(execution.Outcome{Status: http.StatusInternalServerError})
	if got, want := order("cost_optimized"), []string{"c/three", "a/one", "b/two"}; !slices.Equal(got, want) {
		t.Errorf("order with an open circuit = %q, want %q", got, want)
	}
}

// rates are the prices in USD of a token of the question and of the answer.
type rates map[string][2]float64

func (r rates) Estimate(request pricing.EstimateRequest) pricing.EstimateResult {
	price, known := r[request.Model]
	if !known {
		return pricing.EstimateResult{}
	}
	return pricing.EstimateResult{TotalUSD: price[0]*float64(request.InputTokens) + price[1]*float64(request.OutputTokens), Source: pricing.SourceTable}
}

func (r rates) Lookup(string) (pricing.Entry, bool) { return pricing.Entry{}, true }

// What is cheapest depends on the lengths of the question and of the answer.
func TestCheapestModelForARequest(t *testing.T) {
	const reads, writes, unknown = "a/reads", "b/writes", "c/unknown"
	var targets []target
	for _, id := range []string{unknown, reads, writes} {
		targets = append(targets, target{model: provider.Model{ID: id, Provider: id[:1]}})
	}
	h := New(Deps{Reliability: reliability.NewManager(reliability.Config{}, nil)})
	snapshot := &gwruntime.Snapshot{Config: &config.Config{}, Pricing: rates{reads: {1, 10}, writes: {5, 1}}}
	for _, test := range []struct {
		name, question string
		limit          int
		want           []string
	}{
		{"short question", "Why?", 0, []string{writes, reads, unknown}},
		{"answer with a high limit", "Why?", 100_000, []string{writes, reads, unknown}},
		{"answer with a low limit", "Why?", 1, []string{reads, writes, unknown}},
		{"long question", strings.Repeat("Why? ", 2000), 0, []string{reads, writes, unknown}},
	} {
		request := &modality.ChatRequest{MaxTokens: test.limit, Messages: []modality.ChatMessage{{Role: "user", Content: modality.NewTextContent(test.question)}}}
		var order []string
		for _, t := range h.ordered(snapshot, request, targets, config.RoutePolicy{Strategy: "cost_optimized"}) {
			order = append(order, t.model.ID)
		}
		if !slices.Equal(order, test.want) {
			t.Errorf("%s: order = %q, want %q", test.name, order, test.want)
		}
	}
}

func TestPlanLeavesOutRepeatedFallbacks(t *testing.T) {
	g := newGateway(t, both(fallback(openaiModel, xaiModel), fallback(openaiModel, xaiModel, anthropicModel)))
	g.openai.answers(fails(500, "down"))
	g.xai.answers(fails(500, "down"))
	g.anthropic.answers(anthropicMessageOf("pong"))
	document(t, g.post(chatPath, ask(chatPath, assistant, "")), http.StatusOK)
	g.wantCalls(1, 1, 1)
}

// A model can be certified for complete answers and not for streams.
func TestPlanAsksForTheRightOperation(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config) {
		cfg.Manifests.Enabled, cfg.Manifests.Directory = true, "../../../config/provider-manifests"
	})
	for members, want := range map[string]string{"": "interactions.text.unary", `"stream":true`: "interactions.text.stream"} {
		refusal := wantRefusal(t, g.post(chatPath, ask(chatPath, assistant, members)), http.StatusServiceUnavailable, "provider_operation_ineligible")
		if got := at(refusal, "details", "operation"); got != want {
			t.Errorf("operation = %v, want %s", got, want)
		}
	}
}
