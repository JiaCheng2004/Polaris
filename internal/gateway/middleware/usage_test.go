package middleware

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

// requestTrail keeps the rows that the middleware writes.
type requestTrail struct{ rows []store.RequestLog }

func (r *requestTrail) LogRequestBatch(_ context.Context, rows []store.RequestLog) error {
	r.rows = append(r.rows, rows...)
	return nil
}

// used serves one request for a model and returns its rows in the request log.
func used(t *testing.T, recorder *metrics.Recorder, logger *slog.Logger, open bool, handler gin.HandlerFunc) []store.RequestLog {
	t.Helper()
	gin.SetMode(gin.TestMode)
	trail := &requestTrail{}
	requests := store.NewAsyncRequestLogger(trail, discardLog(), store.LoggerConfig{})
	if !open {
		_ = requests.Close(t.Context())
	}
	cfg := config.Default()
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		SetRequestID(c, "request")
		SetTraceID(c, "trace")
		SetAuthContext(c, AuthContext{KeyID: "key", OrganizationID: "organization", ProjectID: "project", PrincipalID: "principal"})
	}, Runtime(gwruntime.NewHolder(&cfg, nil)), Metrics(recorder), Usage(requests, logger))
	engine.POST("/v1/chat/completions", handler)
	serve(engine, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	_ = requests.Close(t.Context())
	return trail.rows
}

func TestUsageLog(t *testing.T) {
	const model = "openai/gpt-6.2-sol"
	counted := RequestOutcome{
		Model: model, Provider: "openai", Modality: modality.ModalityChat, TokenSource: modality.TokenCountSourceProviderReported,
		PromptTokens: 1000, CompletionTokens: 500, CachedInputTokens: 30, CacheWrite5mTokens: 20, CacheWrite1hTokens: 10, ProviderLatencyMs: 7,
	}
	cost := pricing.Default().Estimate(billableUsage(counted))
	if cost.TotalNanos == 0 {
		t.Fatal("the model has no price")
	}
	logged := store.RequestLog{
		RequestID: "request", TraceID: "trace", KeyID: "key", OrganizationID: "organization", ProjectID: "project", PrincipalID: "principal",
		Model: model, Modality: modality.ModalityChat, InterfaceFamily: "chat_completions", TokenSource: "provider_reported", CacheStatus: "miss", FallbackModel: "xai/grok-4.7",
		ProviderLatencyMs: 7, InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500, CachedInputTokens: 30, CacheWrite5mTokens: 20, CacheWrite1hTokens: 10,
		EstimatedCost: cost.TotalUSD, CostNanos: cost.TotalNanos, CostSource: cost.Source, StatusCode: http.StatusCreated,
	}

	told := counted
	told.StatusCode, told.TotalLatencyMs, told.TotalTokens, told.ErrorType = 499, 12345, 1600, "client_disconnected"
	told.InterfaceFamily, told.CacheStatus, told.FallbackModel = "voice", "bypass", "other"
	loggedAsTold := logged
	loggedAsTold.StatusCode, loggedAsTold.TotalLatencyMs, loggedAsTold.TotalTokens, loggedAsTold.ErrorType = 499, 12345, 1600, "client_disconnected"
	loggedAsTold.InterfaceFamily, loggedAsTold.CacheStatus, loggedAsTold.FallbackModel = "voice", "bypass", "other"

	const work = 20 * time.Millisecond
	for name, test := range map[string]struct {
		outcome RequestOutcome
		want    store.RequestLog
	}{
		"what the answer tells":  {counted, logged},
		"what the handler knows": {told, loggedAsTold},
	} {
		recorder := metrics.NewRecorder()
		rows := used(t, recorder, discardLog(), true, func(c *gin.Context) {
			c.Header("X-Polaris-Cache", "miss")
			c.Header("X-Polaris-Fallback", "xai/grok-4.7")
			c.Status(http.StatusCreated)
			SetRequestOutcome(c, test.outcome)
			time.Sleep(work)
		})
		if len(rows) != 1 {
			t.Fatalf("%s: %d rows", name, len(rows))
		}
		row := rows[0]
		if row.TotalLatencyMs < int(work.Milliseconds()) || time.Since(row.CreatedAt) > time.Minute {
			t.Errorf("%s: the request took %d ms until %s", name, row.TotalLatencyMs, row.CreatedAt)
		}
		row.ID, row.CreatedAt = "", time.Time{}
		if test.outcome.TotalLatencyMs == 0 {
			row.TotalLatencyMs = 0
		}
		if !reflect.DeepEqual(row, test.want) {
			t.Errorf("%s: row = %+v\nwant %+v", name, row, test.want)
		}
		scrape := serve(recorder.Handler(), httptest.NewRequest(http.MethodGet, "/metrics", nil)).Body.String()
		for _, want := range []string{
			`polaris_pricing_lookups_total{provider="openai",status="hit"} 1`,
			`,provider="openai",status="miss"} 1`,
		} {
			if !strings.Contains(scrape, want) {
				t.Errorf("%s: the metrics lack %s", name, want)
			}
		}
	}

	for name, outcome := range map[string]RequestOutcome{
		"no model":    {Modality: modality.ModalityChat},
		"no modality": {Model: model},
	} {
		if rows := used(t, nil, discardLog(), true, func(c *gin.Context) { SetRequestOutcome(c, outcome) }); len(rows) != 0 {
			t.Errorf("%s: rows = %+v", name, rows)
		}
	}
	if rows := used(t, nil, discardLog(), true, func(*gin.Context) {}); len(rows) != 0 {
		t.Errorf("a request that asked no model has the rows %+v", rows)
	}
	var log bytes.Buffer
	used(t, nil, slog.New(slog.NewTextHandler(&log, nil)), false, func(c *gin.Context) { SetRequestOutcome(c, counted) })
	if !strings.Contains(log.String(), "usage entry dropped") {
		t.Errorf("nobody learns of the lost entry: %q", &log)
	}
}

// The configuration says at which rates a provider bills the account. A handler that
// knows the rates of its request, for example of an earlier session, keeps them.
func TestOutcomeNamesTheRatesOfTheAccount(t *testing.T) {
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{"openai": {PricingTier: "flex", PricingDeployment: "us"}}
	snapshot := gwruntime.NewHolder(&cfg, nil).Current()
	for name, test := range map[string]struct{ given, want RequestOutcome }{
		"unknown":          {RequestOutcome{Provider: "openai"}, RequestOutcome{Provider: "openai", Tier: "flex", Deployment: "us"}},
		"known tier":       {RequestOutcome{Provider: "openai", Tier: "priority"}, RequestOutcome{Provider: "openai", Tier: "priority", Deployment: "us"}},
		"known deployment": {RequestOutcome{Provider: "openai", Deployment: "eu"}, RequestOutcome{Provider: "openai", Tier: "flex", Deployment: "eu"}},
		"other provider":   {RequestOutcome{Provider: "xai"}, RequestOutcome{Provider: "xai"}},
	} {
		var c gin.Context
		SetRequestOutcome(&c, test.given)
		if got, _ := GetRequestOutcome(&c); !reflect.DeepEqual(got, test.given) {
			t.Errorf("%s, without a configuration: outcome = %+v", name, got)
		}
		SetRuntimeSnapshot(&c, snapshot)
		SetRequestOutcome(&c, test.given)
		if got, _ := GetRequestOutcome(&c); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: outcome = %+v, want %+v", name, got, test.want)
		}
	}
}
