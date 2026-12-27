package middleware

import (
	"log/slog"
	"strings"
	"sync"

	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/gin-gonic/gin"
)

// estimateCost returns what a request costs at the prices of its snapshot. Metrics
// and usage records show it. An answer from a cache of the gateway costs nothing.
func estimateCost(c *gin.Context, outcome RequestOutcome) pricing.EstimateResult {
	if strings.HasPrefix(outcome.CacheStatus, "hit") {
		return pricing.EstimateResult{Source: pricing.SourceCacheHit}
	}
	snapshot, ok := GetRuntimeSnapshot(c)
	if outcome.Model == "" || !ok || snapshot == nil || snapshot.Pricing == nil {
		return pricing.EstimateResult{}
	}
	return snapshot.Pricing.Estimate(billableUsage(outcome))
}

func billableUsage(outcome RequestOutcome) pricing.EstimateRequest {
	return pricing.EstimateRequest{
		Model:              outcome.Model,
		Tier:               outcome.Tier,
		Deployment:         outcome.Deployment,
		InputTokens:        outcome.PromptTokens,
		CachedInputTokens:  outcome.CachedInputTokens,
		CacheWrite5mTokens: outcome.CacheWrite5mTokens,
		CacheWrite1hTokens: outcome.CacheWrite1hTokens,
		OutputTokens:       outcome.CompletionTokens,
		ReasoningTokens:    outcome.ReasoningTokens,
		InputImageTokens:   outcome.InputImageTokens,
		OutputImageTokens:  outcome.OutputImageTokens,
		Images:             outcome.Images,
		InputAudioTokens:   outcome.InputAudioTokens,
		CachedAudioTokens:  outcome.CachedAudioTokens,
		OutputAudioTokens:  outcome.OutputAudioTokens,
		AudioSeconds:       outcome.AudioSeconds,
		OutputAudioSeconds: outcome.OutputAudioSeconds,
		Characters:         outcome.Characters,
		VideoSeconds:       outcome.VideoSeconds,
		VideoResolution:    outcome.VideoResolution,
		VideoWithAudio:     outcome.VideoWithAudio,
	}
}

var reportedPrices sync.Map // by model: its unknown prices are in the log

// reportUnknownPrice warns the operator once per model that records of its cost are
// too low.
func reportUnknownPrice(logger *slog.Logger, model string, cost pricing.EstimateResult) {
	if cost.Source != pricing.SourceMissing && cost.Source != pricing.SourcePartial {
		return
	}
	if _, reported := reportedPrices.LoadOrStore(model, true); reported {
		return
	}
	logger.Warn("the price table does not say what a model costs; records of its cost are too low", "model", model, "unpriced", cost.Unpriced)
}
