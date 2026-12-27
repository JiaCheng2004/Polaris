// Package metrics collects the Prometheus metrics of the gateway.
package metrics

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Recorder struct {
	registry        *prometheus.Registry
	requestsTotal   *prometheus.CounterVec
	requestDuration *prometheus.HistogramVec
	providerLatency *prometheus.HistogramVec
	tokensTotal     *prometheus.CounterVec
	estimatedCost   *prometheus.CounterVec
	pricingLookups  *prometheus.CounterVec
	rateLimitHits   *prometheus.CounterVec
	budgetDenials   *prometheus.CounterVec
	providerErrors  *prometheus.CounterVec
	failovers       *prometheus.CounterVec
	cacheEvents     *prometheus.CounterVec
	toolInvocations *prometheus.CounterVec
	mcpSessions     *prometheus.CounterVec
	activeStreams   *prometheus.GaugeVec

	circuits             circuitCollector
	breakerTransitions   *prometheus.CounterVec
	shedTotal            *prometheus.CounterVec
	retryBudgetExhausted *prometheus.CounterVec
	usageDropped         *prometheus.CounterVec
	idempotentReplays    *prometheus.CounterVec
	rateLimitDegraded    *prometheus.CounterVec
	guardrailEvals       *prometheus.CounterVec
	guardrailLatency     prometheus.Histogram
	semcacheSimilarity   prometheus.Histogram
	semcacheSavings      *prometheus.CounterVec
	semcacheDegraded     prometheus.Gauge
}

// requestBuckets reach from a list of models to a long answer or a session.
var requestBuckets = []float64{0.005, 0.025, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 40, 80, 160, 320, 640}

func NewRecorder() *Recorder {
	registry := prometheus.NewRegistry()

	recorder := &Recorder{
		registry: registry,
		requestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_requests_total",
			Help: "Total HTTP requests served by Polaris.",
		}, []string{"operation", "modality", "status", "provider"}),
		requestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "polaris_request_duration_seconds",
			Help:    "End-to-end request latency in seconds.",
			Buckets: requestBuckets,
		}, []string{"operation", "modality", "provider"}),
		providerLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "polaris_provider_latency_seconds",
			Help:    "Upstream provider latency in seconds.",
			Buckets: requestBuckets,
		}, []string{"operation", "modality", "provider"}),
		tokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_tokens_total",
			Help: "Total tokens processed by Polaris.",
		}, []string{"operation", "modality", "provider", "direction", "token_source"}),
		estimatedCost: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_estimated_cost_usd_total",
			Help: "Estimated cost in USD.",
		}, []string{"operation", "modality", "provider", "cost_source"}),
		pricingLookups: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_pricing_lookups_total",
			Help: "Pricing catalog lookups by provider and lookup status.",
		}, []string{"provider", "status"}),
		rateLimitHits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_rate_limit_hits_total",
			Help: "Total rate-limit rejections by operation class.",
		}, []string{"operation"}),
		budgetDenials: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_budget_denials_total",
			Help: "Total hard budget denials by operation.",
		}, []string{"operation"}),
		providerErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_provider_errors_total",
			Help: "Total upstream provider errors by provider and error type.",
		}, []string{"provider", "error_type"}),
		failovers: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_failovers_total",
			Help: "Total successful failovers between providers by operation.",
		}, []string{"operation", "from_provider", "to_provider"}),
		cacheEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_cache_events_total",
			Help: "Total response cache events by operation, provider, and status.",
		}, []string{"operation", "provider", "status"}),
		toolInvocations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_tool_invocations_total",
			Help: "Total local tool invocations by operation and status.",
		}, []string{"operation", "status"}),
		mcpSessions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_mcp_requests_total",
			Help: "Total MCP broker requests by operation and status.",
		}, []string{"operation", "status"}),
		activeStreams: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "polaris_active_streams",
			Help: "Currently active streaming responses.",
		}, []string{"operation", "modality", "provider"}),
		breakerTransitions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_breaker_transitions_total",
			Help: "Total circuit-breaker state transitions per model. " + connectionCircuit,
		}, []string{"provider", "model", "from", "to"}),
		shedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_shed_total",
			Help: "Total attempts shed by the reliability manager, by reason.",
		}, []string{"provider", "reason"}),
		retryBudgetExhausted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_retry_budget_exhausted_total",
			Help: "Total failover attempts denied because the retry budget was exhausted.",
		}, []string{"provider"}),
		usageDropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_usage_dropped_total",
			Help: "Total usage/audit log rows dropped, by kind and reason.",
		}, []string{"kind", "reason"}),
		idempotentReplays: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_idempotent_replays_total",
			Help: "Total idempotency-key replays served from cache, by operation.",
		}, []string{"operation"}),
		rateLimitDegraded: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_rate_limit_degraded_total",
			Help: "Total requests where the primary rate limiter was unavailable, by fail mode and action.",
		}, []string{"mode", "action"}),
		guardrailEvals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_guardrail_evaluations_total",
			Help: "Total guardrail detector matches by detector, action, and phase.",
		}, []string{"detector", "action", "phase"}),
		semcacheSimilarity: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "polaris_semcache_similarity",
			Help:    "Cosine similarity of semantic cache hits.",
			Buckets: []float64{0.5, 0.7, 0.8, 0.85, 0.9, 0.92, 0.95, 0.97, 0.99, 1.0},
		}),
		semcacheSavings: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "polaris_semcache_savings_usd_total",
			Help: "Estimated USD saved by semantic cache hits.",
		}, []string{"provider"}),
		semcacheDegraded: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "polaris_semcache_degraded",
			Help: "1 when the semantic cache is in exact-only degraded mode.",
		}),
		guardrailLatency: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "polaris_guardrail_latency_seconds",
			Help:    "Guardrail evaluation latency in seconds.",
			Buckets: []float64{0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1},
		}),
	}

	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		recorder.requestsTotal,
		recorder.requestDuration,
		recorder.providerLatency,
		recorder.tokensTotal,
		recorder.estimatedCost,
		recorder.pricingLookups,
		recorder.rateLimitHits,
		recorder.budgetDenials,
		recorder.providerErrors,
		recorder.failovers,
		recorder.cacheEvents,
		recorder.toolInvocations,
		recorder.mcpSessions,
		recorder.activeStreams,
		&recorder.circuits,
		recorder.breakerTransitions,
		recorder.shedTotal,
		recorder.retryBudgetExhausted,
		recorder.usageDropped,
		recorder.idempotentReplays,
		recorder.rateLimitDegraded,
		recorder.guardrailEvals,
		recorder.guardrailLatency,
		recorder.semcacheSimilarity,
		recorder.semcacheSavings,
		recorder.semcacheDegraded,
	)

	return recorder
}

func (r *Recorder) Handler() http.Handler {
	if r == nil {
		return promhttp.Handler()
	}
	return promhttp.HandlerFor(r.registry, promhttp.HandlerOpts{})
}

func (r *Recorder) ObserveRequest(operation string, modality string, provider string, statusCode int, totalLatency time.Duration, providerLatencyMs int, promptTokens int, completionTokens int, tokenSource string, estimatedCost float64, costSource string) {
	if r == nil {
		return
	}

	operation = normalizeOperation(operation)
	modality = normalizeModality(modality)
	provider = normalizeProvider(provider)
	status := normalizeHTTPStatus(statusCode)
	r.requestsTotal.WithLabelValues(operation, modality, status, provider).Inc()
	r.requestDuration.WithLabelValues(operation, modality, provider).Observe(totalLatency.Seconds())

	if providerLatencyMs > 0 {
		r.providerLatency.WithLabelValues(operation, modality, provider).Observe(float64(providerLatencyMs) / 1000)
	}
	tokenSource = normalizeTokenSource(tokenSource)
	if promptTokens > 0 {
		r.tokensTotal.WithLabelValues(operation, modality, provider, "input", tokenSource).Add(float64(promptTokens))
	}
	if completionTokens > 0 {
		r.tokensTotal.WithLabelValues(operation, modality, provider, "output", tokenSource).Add(float64(completionTokens))
	}
	if estimatedCost > 0 {
		r.estimatedCost.WithLabelValues(operation, modality, provider, normalizeCostSource(costSource)).Add(estimatedCost)
	}
}

func (r *Recorder) IncPricingLookup(provider string, status string) {
	if r == nil {
		return
	}
	r.pricingLookups.WithLabelValues(normalizeProvider(provider), normalizePricingStatus(status)).Inc()
}

func (r *Recorder) IncRateLimit(operation string) {
	if r == nil {
		return
	}
	r.rateLimitHits.WithLabelValues(normalizeOperation(operation)).Inc()
}

func (r *Recorder) IncBudgetDenial(operation string) {
	if r == nil {
		return
	}
	r.budgetDenials.WithLabelValues(normalizeOperation(operation)).Inc()
}

func (r *Recorder) IncFailover(operation string, fromProvider string, toProvider string) {
	if r == nil {
		return
	}
	r.failovers.WithLabelValues(normalizeOperation(operation), normalizeProvider(fromProvider), normalizeProvider(toProvider)).Inc()
}

func (r *Recorder) IncProviderError(provider string, errorType string) {
	if r == nil || provider == "" || errorType == "" {
		return
	}
	r.providerErrors.WithLabelValues(normalizeProvider(provider), errorType).Inc()
}

// IncBreakerTransition records that a circuit changed its state. An empty model
// stands for the connection to the provider.
func (r *Recorder) IncBreakerTransition(provider, model, from, to string) {
	if r == nil || provider == "" {
		return
	}
	r.breakerTransitions.WithLabelValues(normalizeProvider(provider), model, from, to).Inc()
}

// IncShed records an attempt shed by the reliability manager.
func (r *Recorder) IncShed(provider, reason string) {
	if r == nil || provider == "" {
		return
	}
	r.shedTotal.WithLabelValues(normalizeProvider(provider), reason).Inc()
}

// IncRetryBudgetExhausted records a failover denied by the retry budget.
func (r *Recorder) IncRetryBudgetExhausted(provider string) {
	if r == nil {
		return
	}
	if provider == "" {
		provider = "unknown"
	}
	r.retryBudgetExhausted.WithLabelValues(normalizeProvider(provider)).Inc()
}

// IncUsageDropped records a dropped usage/audit log row.
func (r *Recorder) IncUsageDropped(kind, reason string) {
	if r == nil {
		return
	}
	if kind == "" {
		kind = "request"
	}
	if reason == "" {
		reason = "unknown"
	}
	r.usageDropped.WithLabelValues(kind, reason).Inc()
}

// IncIdempotentReplay records an idempotency-key replay served from cache.
func (r *Recorder) IncIdempotentReplay(operation string) {
	if r == nil {
		return
	}
	r.idempotentReplays.WithLabelValues(normalizeOperation(operation)).Inc()
}

// IncGuardrailEvaluation records a guardrail detector match.
func (r *Recorder) IncGuardrailEvaluation(detector, action, phase string) {
	if r == nil || detector == "" {
		return
	}
	r.guardrailEvals.WithLabelValues(detector, action, phase).Inc()
}

// ObserveGuardrailLatency records guardrail evaluation latency in seconds.
func (r *Recorder) ObserveGuardrailLatency(seconds float64) {
	if r == nil {
		return
	}
	r.guardrailLatency.Observe(seconds)
}

// ObserveSemanticSimilarity records the cosine similarity of a semantic hit.
func (r *Recorder) ObserveSemanticSimilarity(score float64) {
	if r == nil {
		return
	}
	r.semcacheSimilarity.Observe(score)
}

// AddCacheSavings adds estimated USD saved by a semantic hit.
func (r *Recorder) AddCacheSavings(provider string, usd float64) {
	if r == nil {
		return
	}
	r.semcacheSavings.WithLabelValues(normalizeProvider(provider)).Add(usd)
}

// SetSemcacheDegraded sets the exact-only degraded gauge.
func (r *Recorder) SetSemcacheDegraded(degraded bool) {
	if r == nil {
		return
	}
	v := 0.0
	if degraded {
		v = 1.0
	}
	r.semcacheDegraded.Set(v)
}

// IncRateLimitDegraded records a request where the primary rate limiter was
// unavailable. action is "fallback" (degraded to local counting), "allowed"
// (fail-open), or "rejected" (fail-closed 503).
func (r *Recorder) IncRateLimitDegraded(mode, action string) {
	if r == nil {
		return
	}
	if mode == "" {
		mode = "open"
	}
	if action == "" {
		action = "unknown"
	}
	r.rateLimitDegraded.WithLabelValues(mode, action).Inc()
}

// IncCacheEvent implements semcache.MetricsSink. Semantic cache metrics carry
// only the configured provider slug; model and namespace identifiers must
// never become Prometheus labels.
func (r *Recorder) IncCacheEvent(status string, provider string) {
	if r == nil {
		return
	}
	r.incCacheEvent("semantic_cache", provider, status)
}

// IncRequestCacheEvent records exact-cache behavior for a public operation.
func (r *Recorder) IncRequestCacheEvent(operation string, provider string, status string) {
	if r == nil {
		return
	}
	r.incCacheEvent(operation, provider, status)
}

func (r *Recorder) incCacheEvent(operation string, provider string, status string) {
	r.cacheEvents.WithLabelValues(normalizeOperation(operation), normalizeProvider(provider), normalizeCacheStatus(status)).Inc()
}

func (r *Recorder) IncToolInvocation(status string) {
	if r == nil {
		return
	}
	r.toolInvocations.WithLabelValues("local_tool_call", normalizeExecutionStatus(status)).Inc()
}

func (r *Recorder) IncMCPRequest(operation string, status string) {
	if r == nil {
		return
	}
	r.mcpSessions.WithLabelValues(normalizeOperation(operation), normalizeExecutionStatus(status)).Inc()
}

func (r *Recorder) StartStream(operation string, modality string, provider string) func() {
	if r == nil {
		return func() {}
	}

	operation = normalizeOperation(operation)
	modality = normalizeModality(modality)
	provider = normalizeProvider(provider)
	r.activeStreams.WithLabelValues(operation, modality, provider).Inc()
	var once sync.Once

	return func() {
		once.Do(func() {
			r.activeStreams.WithLabelValues(operation, modality, provider).Dec()
		})
	}
}

// Metric labels are deliberately normalized at the recorder boundary. Most
// callers already supply enums or configuration-backed provider slugs, but the
// boundary remains the final defense against tenant-controlled cardinality.
func normalizeOperation(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "interactions":
		return "interactions"
	case "chat_completions":
		return "chat_completions"
	case "responses":
		return "responses"
	case "messages":
		return "messages"
	case "embeddings":
		return "embeddings"
	case "images":
		return "images"
	case "video", "videos", "/v1/videos":
		return "videos"
	case "voice":
		return "voice"
	case "voice_streaming", "audio_sessions", "realtime":
		return "realtime"
	case "files":
		return "files"
	case "mcp":
		return "mcp"
	case "mcp_binding":
		return "mcp_binding"
	case "mcp_aggregate":
		return "mcp_aggregate"
	case "local_tool_call":
		return "local_tool_call"
	case "semantic_cache":
		return "semantic_cache"
	case "files_upload":
		return "files_upload"
	case "files_read":
		return "files_read"
	case "requests":
		return "requests"
	default:
		return "unknown"
	}
}

func normalizeModality(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "chat", "image", "video", "voice", "embed", "audio", "files":
		return strings.ToLower(strings.TrimSpace(value))
	case "mcp":
		return "mcp"
	default:
		return "unknown"
	}
}

func normalizeProvider(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > 64 {
		return "unknown"
	}
	for index, character := range value {
		if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') || (index > 0 && (character == '-' || character == '_')) {
			continue
		}
		return "unknown"
	}
	return value
}

func normalizeHTTPStatus(statusCode int) string {
	if statusCode < 100 || statusCode > 599 {
		return "unknown"
	}
	return strconv.Itoa(statusCode)
}

func normalizeTokenSource(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "provider_reported", "estimated", "unavailable":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "unavailable"
	}
}

func normalizeCostSource(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case pricing.SourceTable, pricing.SourcePartial, pricing.SourceMissing, pricing.SourceCacheHit:
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "unknown"
	}
}

func normalizePricingStatus(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "hit", "glob_hit", "miss":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "unknown"
	}
}

func normalizeCacheStatus(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "hit", "hit-semantic", "miss", "bypass", "degraded", "error":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "unknown"
	}
}

func normalizeExecutionStatus(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "ok", "error", "disabled", "forbidden":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "unknown"
	}
}
