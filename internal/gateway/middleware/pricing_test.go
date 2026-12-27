package middleware

import (
	"bytes"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/gin-gonic/gin"
)

func TestEstimateCost(t *testing.T) {
	cfg := config.Default()
	var withPrices, without gin.Context
	SetRuntimeSnapshot(&withPrices, gwruntime.NewHolder(&cfg, nil).Current())
	usage := RequestOutcome{Model: "openai/gpt-6.2-sol", PromptTokens: 1000, CompletionTokens: 500}
	cached := usage
	cached.CacheStatus = "hit-semantic"
	for name, test := range map[string]struct {
		c       *gin.Context
		outcome RequestOutcome
		want    pricing.EstimateResult
	}{
		"priced":              {&withPrices, usage, pricing.Default().Estimate(pricing.EstimateRequest{Model: "openai/gpt-6.2-sol", InputTokens: 1000, OutputTokens: 500})},
		"answered by a cache": {&withPrices, cached, pricing.EstimateResult{Source: pricing.SourceCacheHit}},
		"not about a model":   {&withPrices, RequestOutcome{}, pricing.EstimateResult{}},
		"no configuration":    {&without, usage, pricing.EstimateResult{}},
	} {
		if got := estimateCost(test.c, test.outcome); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: cost = %+v, want %+v", name, got, test.want)
		}
	}
}

// Every count of an outcome must reach the price table, or a provider would be used
// for free.
func TestBillableUsageCoversTheOutcome(t *testing.T) {
	notBilled := map[string]bool{"ProviderLatencyMs": true, "TotalLatencyMs": true, "StatusCode": true, "TotalTokens": true, "Exposure": true}
	outcome := reflect.TypeFor[RequestOutcome]()
	for _, field := range reflect.VisibleFields(outcome) {
		value := reflect.New(outcome).Elem()
		switch field.Type.Kind() {
		case reflect.Int:
			value.FieldByIndex(field.Index).SetInt(1)
		case reflect.Float64:
			value.FieldByIndex(field.Index).SetFloat(1)
		default:
			continue
		}
		if field.Type == reflect.TypeFor[execution.Exposure]() || notBilled[field.Name] {
			continue
		}
		if billableUsage(value.Interface().(RequestOutcome)) == (pricing.EstimateRequest{}) {
			t.Errorf("%s is not billed", field.Name)
		}
	}
}

func TestReportUnknownPrice(t *testing.T) {
	reportedPrices.Clear()
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	for range 3 {
		reportUnknownPrice(logger, "own/priced", pricing.EstimateResult{Source: pricing.SourceTable})
		reportUnknownPrice(logger, "own/cached", pricing.EstimateResult{Source: pricing.SourceCacheHit})
		reportUnknownPrice(logger, "own/missing", pricing.EstimateResult{Source: pricing.SourceMissing})
		reportUnknownPrice(logger, "own/partial", pricing.EstimateResult{Source: pricing.SourcePartial, Unpriced: []string{"input audio"}})
	}
	if got := log.String(); strings.Count(got, "\n") != 2 || !strings.Contains(got, "own/missing") || !strings.Contains(got, `own/partial unpriced="[input audio]"`) {
		t.Errorf("log:\n%s", got)
	}
}
