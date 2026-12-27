package middleware

import (
	"cmp"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/gin-gonic/gin"
)

func Metrics(recorder *metrics.Recorder) gin.HandlerFunc {
	return func(c *gin.Context) {
		if recorder == nil {
			c.Next()
			return
		}
		start := time.Now()
		defer observeRequest(c, recorder, start)
		c.Next()
	}
}

// answeredStatus returns the status of a request for reports. A failure after the first
// part of a stream and the end of a WebSocket are only in the outcome.
func answeredStatus(c *gin.Context, outcome RequestOutcome) int {
	return cmp.Or(outcome.StatusCode, c.Writer.Status())
}

func observeRequest(c *gin.Context, recorder *metrics.Recorder, start time.Time) {
	outcome, _ := GetRequestOutcome(c)
	provider := outcome.Provider
	modality := string(outcome.Modality)
	cost := estimateCost(c, outcome)
	interfaceFamily := cmp.Or(outcome.InterfaceFamily, interfaceFamilyFromPath(c.FullPath()))
	tokenSource := usageTokenSource(outcome)

	recorder.ObserveRequest(
		interfaceFamily,
		modality,
		provider,
		answeredStatus(c, outcome),
		time.Since(start),
		outcome.ProviderLatencyMs,
		outcome.PromptTokens,
		outcome.CompletionTokens,
		tokenSource,
		cost.TotalUSD,
		cost.Source,
	)
	if cost.LookupStatus != "" {
		recorder.IncPricingLookup(provider, cost.LookupStatus)
	}
	if cacheStatus := strings.TrimSpace(c.Writer.Header().Get("X-Polaris-Cache")); cacheStatus != "" {
		recorder.IncRequestCacheEvent(interfaceFamily, provider, cacheStatus)
	}
}
