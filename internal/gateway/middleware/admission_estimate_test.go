package middleware

import (
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/pricing"
)

func TestCalculateAdmissionEstimateTakesMaximumWithinScenarioGroup(t *testing.T) {
	catalog := pricing.Default()
	base := pricing.EstimateRequest{
		AdmissionGroup: "target-1",
		Model:          "openai/gpt-6.2-sol",
		InputTokens:    1_000_000,
		OutputTokens:   1000,
	}
	scenarios := []pricing.EstimateRequest{base}
	read := base
	read.CachedInputTokens = read.InputTokens
	scenarios = append(scenarios, read)
	write5m := base
	write5m.CacheWrite5mTokens = write5m.InputTokens
	scenarios = append(scenarios, write5m)
	write1h := base
	write1h.CacheWrite1hTokens = write1h.InputTokens
	scenarios = append(scenarios, write1h)

	want := int64(0)
	for _, scenario := range scenarios {
		if cost := catalog.Estimate(scenario).TotalNanos; cost > want {
			want = cost
		}
	}
	got, complete := sumEstimates(catalog, scenarios)
	if !complete || got != want {
		t.Fatalf("sumEstimates() = %d, %t; want %d, true", got, complete, want)
	}

	secondTarget := base
	secondTarget.AdmissionGroup = "target-2"
	secondCost := catalog.Estimate(secondTarget).TotalNanos
	got, complete = sumEstimates(catalog, append(scenarios, secondTarget))
	if !complete || got != want+secondCost {
		t.Fatalf("additive target estimate = %d, %t; want %d, true", got, complete, want+secondCost)
	}
}
