package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/gateway/responsecache"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/semcache"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// similarQuestion looks for the stored answer to a question like the one that the
// request asks. A nil one belongs to a request that must go to its provider.
type similarQuestion struct {
	query   *semcache.Query
	model   provider.Model
	prices  pricing.Estimator
	metrics *metrics.Recorder
}

// similar decides whether the semantic cache may answer a chat completion. The
// request has to be as the guardrails left it: a redacted question must neither be
// stored as it was nor share its answer with another one.
func (h *Handler) similar(c *gin.Context, t *turn, checked *modality.ChatRequest) *similarQuestion {
	settings := t.snapshot.Config.Cache.ResponseCache
	if h.responses == nil || !settings.Enabled || !settings.Semantic.Enabled || t.format.name() != chatCompletions {
		return nil
	}
	policy, err := h.responses.Namespace(c, t.snapshot)
	if err != nil {
		return nil
	}
	model := t.targets[0].model
	query := h.semantic.Query(semcache.Scope{
		Project:  middleware.GetAuthContext(c).ProjectID,
		Policy:   policy,
		Provider: model.Provider,
		Model:    model.ID,
	}, semcache.Settings{
		EmbeddingModel: settings.Semantic.EmbeddingModel,
		Threshold:      settings.SimilarityThreshold,
		TTL:            settings.TTL,
		MaxEntries:     settings.MaxEntriesPerModel,
		MaxTurns:       settings.Semantic.MaxTurns,
		MaxTemperature: settings.Semantic.MaxTemperature,
	}, checked, semcache.OptIn(c.Request.Header.Values("X-Polaris-Cache-Control")))
	if query == nil {
		return nil
	}
	return &similarQuestion{query: query, model: model, prices: t.snapshot.Pricing, metrics: t.metrics}
}

// serve answers the request if there is an answer.
func (q *similarQuestion) serve(c *gin.Context) bool {
	if q == nil {
		return false
	}
	ctx, span := q.span(c, "cache.lookup")
	defer span.End()
	document, verdict, err := q.query.Lookup(ctx)
	if err != nil {
		obs.RecordSpanError(span, err)
	}
	span.SetAttributes(attribute.String("polaris.cache_status", string(verdict)))
	c.Header(responsecache.Header, string(verdict))
	if verdict != semcache.VerdictHit {
		return false
	}
	var stored struct {
		Usage modality.Usage `json:"usage"`
	}
	_ = json.Unmarshal(document, &stored) // it was encoded here
	outcome := middleware.RequestOutcome{
		Model:           q.model.ID,
		Provider:        q.model.Provider,
		Modality:        modality.ModalityChat,
		InterfaceFamily: chatCompletions,
		StatusCode:      http.StatusOK,
		CacheStatus:     string(verdict),
	}
	outcome.SetUsage(stored.Usage, false)
	middleware.SetRequestOutcome(c, outcome)

	saved := endpoint.Estimate(q.model)
	saved.InputTokens, saved.OutputTokens = outcome.PromptTokens, outcome.CompletionTokens
	q.metrics.AddCacheSavings(q.model.Provider, q.prices.Estimate(saved).TotalUSD)
	c.Data(http.StatusOK, jsonContentType, document)
	return true
}

// store keeps the answer that the caller gets, for the questions that follow.
func (q *similarQuestion) store(c *gin.Context, document []byte) {
	if q == nil {
		return
	}
	ctx, span := q.span(c, "cache.store")
	defer span.End()
	if err := q.query.Store(ctx, document); err != nil {
		obs.RecordSpanError(span, err)
	}
}

// reusable reports whether an answer is worth keeping for other questions: the model has
// said all that it wanted to say, and that is not a refusal.
func reusable(response *modality.ChatResponse) bool {
	return !slices.ContainsFunc(response.Choices, func(choice modality.ChatChoice) bool {
		return choice.FinishReason != "stop" || choice.Message.Refusal != ""
	})
}

func (q *similarQuestion) span(c *gin.Context, name string) (context.Context, trace.Span) {
	return obs.StartInternalSpan(c.Request.Context(), name,
		attribute.String("polaris.cache_layer", "semantic_cache"),
		attribute.String("polaris.cache_kind", "semantic"),
		attribute.String("polaris.model", q.model.ID),
	)
}

// PurgeSemanticCache forgets the stored questions of a project, of a model or of
// both. Without a filter it forgets all that the caller administers.
func (h *Handler) PurgeSemanticCache(c *gin.Context) error {
	body, err := endpoint.ReadBody(c)
	if err != nil {
		return err
	}
	var filter struct {
		Model   string `json:"model"`
		Project string `json:"project"`
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := endpoint.DecodeObject(body, &filter); err != nil {
			return err
		}
	}
	if auth := middleware.GetAuthContext(c); auth.Mode == string(config.AuthModeProject) {
		if filter.Project != "" && filter.Project != auth.ProjectID {
			return apierror.NewError(http.StatusForbidden, "permission_error", "cross_project_scope_forbidden", "project", "Project administrators can purge only their authenticated project's semantic cache.")
		}
		filter.Project = auth.ProjectID
	}
	c.JSON(http.StatusOK, gin.H{"object": "cache.purge", "purged": h.semantic.Purge(filter.Project, filter.Model)})
	return nil
}
