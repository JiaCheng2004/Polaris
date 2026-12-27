package middleware

import (
	"cmp"
	"log/slog"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

func Usage(requestLogger *store.AsyncRequestLogger, logger *slog.Logger) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}

	return func(c *gin.Context) {
		if requestLogger == nil {
			c.Next()
			return
		}
		start := time.Now()
		defer logUsage(c, requestLogger, logger, start)
		c.Next()
	}
}

func logUsage(c *gin.Context, requestLogger *store.AsyncRequestLogger, logger *slog.Logger, start time.Time) {
	outcome, ok := GetRequestOutcome(c)
	if !ok || outcome.Modality == "" || outcome.Model == "" {
		return
	}

	auth := GetAuthContext(c)
	if outcome.StatusCode == 0 {
		outcome.StatusCode = c.Writer.Status()
	}
	if outcome.TotalLatencyMs == 0 {
		outcome.TotalLatencyMs = int(time.Since(start).Milliseconds())
	}
	if outcome.TotalTokens == 0 {
		outcome.TotalTokens = outcome.PromptTokens + outcome.CompletionTokens
	}
	cost := estimateCost(c, outcome)
	reportUnknownPrice(logger, outcome.Model, cost)

	entry := store.RequestLog{
		RequestID:          GetRequestID(c),
		OrganizationID:     auth.OrganizationID,
		KeyID:              auth.KeyID,
		ProjectID:          auth.ProjectID,
		PrincipalID:        auth.PrincipalID,
		Model:              outcome.Model,
		Modality:           outcome.Modality,
		InterfaceFamily:    cmp.Or(outcome.InterfaceFamily, interfaceFamilyFromPath(c.FullPath())),
		TokenSource:        usageTokenSource(outcome),
		CacheStatus:        cmp.Or(outcome.CacheStatus, c.Writer.Header().Get("X-Polaris-Cache")),
		FallbackModel:      cmp.Or(outcome.FallbackModel, c.Writer.Header().Get("X-Polaris-Fallback")),
		TraceID:            GetTraceID(c),
		Toolset:            outcome.Toolset,
		MCPBinding:         outcome.MCPBinding,
		ProviderLatencyMs:  outcome.ProviderLatencyMs,
		TotalLatencyMs:     outcome.TotalLatencyMs,
		InputTokens:        outcome.PromptTokens,
		OutputTokens:       outcome.CompletionTokens,
		TotalTokens:        outcome.TotalTokens,
		CachedInputTokens:  outcome.CachedInputTokens,
		CacheWrite5mTokens: outcome.CacheWrite5mTokens,
		CacheWrite1hTokens: outcome.CacheWrite1hTokens,
		EstimatedCost:      cost.TotalUSD,
		CostNanos:          cost.TotalNanos,
		CostSource:         cost.Source,
		StatusCode:         outcome.StatusCode,
		ErrorType:          outcome.ErrorType,
		CreatedAt:          time.Now().UTC(),
	}

	if !requestLogger.Log(entry) {
		logger.Warn("usage entry dropped", "request_id", entry.RequestID, "model", entry.Model)
	}
}

func usageTokenSource(outcome RequestOutcome) string {
	switch outcome.TokenSource {
	case "provider_reported", "estimated", "unavailable":
		return string(outcome.TokenSource)
	default:
		return "unavailable"
	}
}

func interfaceFamilyFromPath(path string) string {
	switch {
	case path == "/v1/interactions":
		return "interactions"
	case path == "/v1/chat/completions":
		return "chat_completions"
	case path == "/v1/responses":
		return "responses"
	case path == "/v1/messages":
		return "messages"
	case path == "/v1/embeddings":
		return "embeddings"
	case strings.HasPrefix(path, "/v1/images/"):
		return "images"
	case strings.HasPrefix(path, "/v1/videos"):
		return "video"
	case path == "/v1/audio/speech" || path == "/v1/audio/transcriptions":
		return "voice"
	case strings.HasPrefix(path, "/v1/audio/transcriptions/stream"):
		return "voice_streaming"
	case strings.HasPrefix(path, "/v1/realtime/sessions"):
		return "audio_sessions"
	default:
		return ""
	}
}
