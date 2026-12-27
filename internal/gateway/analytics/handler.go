// Package analytics serves reports about what has happened: the usage of credentials,
// projects, and the whole gateway, and the audit trail.
package analytics

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

const (
	// standardPeriod is the length of a report whose beginning is not set.
	standardPeriod = 30 * 24 * time.Hour

	standardEvents = 25
	maxEvents      = 100
)

// Store reads the request log and the audit trail.
type Store interface {
	GetUsage(ctx context.Context, filter store.UsageFilter) (store.UsageReport, error)
	GetUsageByModel(ctx context.Context, filter store.UsageFilter) (store.UsageReport, error)
	SummarizeUsage(ctx context.Context, filter store.UsageFilter, dimension string) ([]store.UsageSummaryRow, error)
	ListAuditEvents(ctx context.Context, filter store.AuditFilter) ([]store.AuditEvent, error)
}

// Handler serves the reports.
type Handler struct{ store Store }

// New returns a Handler.
func New(reports Store) *Handler { return &Handler{store: reports} }

// KeyUsage handles GET /v1/usage: what the caller's own credential has used.
func (h *Handler) KeyUsage(c *gin.Context) error {
	filter, err := usageFilter(c)
	if err != nil {
		return err
	}
	if filter.KeyID = middleware.GetAuthContext(c).KeyID; filter.KeyID == "" {
		return errors.New("a credential without an ID must not see the usage of all others")
	}
	report := h.store.GetUsage
	switch c.DefaultQuery("group_by", "day") {
	case "day":
	case "model":
		report = h.store.GetUsageByModel
	default:
		return apierror.InvalidRequest("invalid_group_by", "group_by", "Query parameter 'group_by' must be 'day' or 'model'.")
	}
	ctx := c.Request.Context()
	usage, err := report(ctx, filter)
	if err != nil {
		return endpoint.StoreError(ctx, err)
	}
	c.JSON(http.StatusOK, struct {
		From                time.Time          `json:"from"`
		To                  time.Time          `json:"to"`
		TotalRequests       int64              `json:"total_requests"`
		TotalTokens         int64              `json:"total_tokens"`
		TotalCostUSD        float64            `json:"total_cost_usd"`
		CostSourceBreakdown map[string]int64   `json:"cost_source_breakdown"`
		ByDay               []store.DailyUsage `json:"by_day"`
		ByModel             []store.ModelUsage `json:"by_model"`
	}{
		*filter.From, *filter.To, usage.TotalRequests, usage.TotalTokens, usage.TotalCost, usage.CostSourceBreakdown,
		endpoint.Slice(usage.ByDay), endpoint.Slice(usage.ByModel),
	})
	return nil
}

// usageFilter reads what the usage reports have in common.
func usageFilter(c *gin.Context) (filter store.UsageFilter, err error) {
	if filter.From, filter.To, err = endpoint.QueryRange(c); err != nil {
		return filter, err
	}
	if filter.To == nil {
		now := time.Now().UTC()
		filter.To = &now
	}
	if filter.From == nil {
		from := filter.To.Add(-standardPeriod)
		filter.From = &from
	}
	if filter.From.After(*filter.To) {
		return filter, apierror.InvalidRequest("invalid_range", "from", "Query parameter 'from' must not be in the future.")
	}
	if filter.Model, err = endpoint.QueryText(c, "model"); err != nil {
		return filter, err
	}
	if filter.Modality = modality.Modality(c.Query("modality")); filter.Modality != "" && !filter.Modality.Valid() {
		return filter, apierror.InvalidRequest("invalid_modality", "modality", "Query parameter 'modality' does not name a modality.")
	}
	return filter, nil
}

// row is what one group of requests has used.
type row struct {
	Key                  string  `json:"key"`
	Requests             int64   `json:"requests"`
	InputTokens          int64   `json:"input_tokens"`
	OutputTokens         int64   `json:"output_tokens"`
	CachedInputTokens    int64   `json:"cached_input_tokens"`
	CacheWriteTokens     int64   `json:"cache_write_tokens"`
	TotalTokens          int64   `json:"total_tokens"`
	CostUSD              float64 `json:"cost_usd"`
	Errors               int64   `json:"errors"`
	AvgProviderLatencyMs float64 `json:"avg_provider_latency_ms"`
	AvgTotalLatencyMs    float64 `json:"avg_total_latency_ms"`
}

func describe(sums store.UsageSummaryRow) row {
	requests := float64(max(sums.Requests, 1))
	return row{
		Key: sums.Key, Requests: sums.Requests,
		InputTokens: sums.InputTokens, OutputTokens: sums.OutputTokens,
		CachedInputTokens: sums.CachedInputTokens, CacheWriteTokens: sums.CacheWriteTokens, TotalTokens: sums.TotalTokens,
		CostUSD: sums.CostUSD, Errors: sums.Errors,
		AvgProviderLatencyMs: float64(sums.ProviderLatencySumMs) / requests, AvgTotalLatencyMs: float64(sums.TotalLatencySumMs) / requests,
	}
}

// groupings are the ways to partition a report. All but provider are also dimensions of
// the store.
var groupings = []string{"day", "model", "provider", "modality", "status", "token_source", "cost_source", "error_type", "interface_family"}

// Usage handles GET /v1/admin/usage: what a key, a project, or everybody has used.
func (h *Handler) Usage(c *gin.Context) error {
	filter, err := usageFilter(c)
	if err != nil {
		return err
	}
	scope, err := restrict(c, &filter)
	if err != nil {
		return err
	}
	grouping := c.DefaultQuery("group_by", "day")
	if !slices.Contains(groupings, grouping) {
		return apierror.InvalidRequest("invalid_group_by", "group_by", "Query parameter 'group_by' must be one of "+strings.Join(groupings, ", ")+".")
	}

	ctx := c.Request.Context()
	total, err := h.store.SummarizeUsage(ctx, filter, "")
	if err != nil {
		return endpoint.StoreError(ctx, err)
	}
	var groups []store.UsageSummaryRow
	if grouping == "provider" {
		groups, err = h.store.SummarizeUsage(ctx, filter, "model")
		groups = byProvider(groups)
	} else {
		groups, err = h.store.SummarizeUsage(ctx, filter, grouping)
	}
	if err != nil {
		return endpoint.StoreError(ctx, err)
	}

	totals, rows := row{Key: "total"}, []row{}
	if len(total) > 0 {
		totals = describe(total[0])
	}
	for _, group := range groups {
		rows = append(rows, describe(group))
	}
	c.JSON(http.StatusOK, struct {
		From    time.Time `json:"from"`
		To      time.Time `json:"to"`
		Scope   string    `json:"scope"`
		GroupBy string    `json:"group_by"`
		Totals  row       `json:"totals"`
		Rows    []row     `json:"rows"`
	}{*filter.From, *filter.To, scope, grouping, totals, rows})
	return nil
}

// restrict adds to a filter whose usage the caller asks for and may see, and returns the
// scope of the report.
func restrict(c *gin.Context, filter *store.UsageFilter) (string, error) {
	var err error
	if filter.ProjectID, err = visibleProject(c); err != nil {
		return "", err
	}
	if filter.KeyID, err = endpoint.QueryText(c, "key_id"); err != nil {
		return "", err
	}
	if filter.Provider, err = endpoint.QueryText(c, "provider"); err != nil {
		return "", err
	}
	standard, ofOneProject := "global", middleware.GetAuthContext(c).Mode == string(config.AuthModeProject)
	if ofOneProject {
		standard = "project"
	}
	scope := c.DefaultQuery("scope", standard)
	switch {
	case scope != "global" && scope != "project" && scope != "key":
		return "", apierror.InvalidRequest("invalid_scope", "scope", "Query parameter 'scope' must be 'global', 'project', or 'key'.")
	case scope == "global" && ofOneProject:
		return "", otherProjects("scope")
	case scope == "project" && filter.ProjectID == "":
		return "", apierror.InvalidRequest("missing_project_id", "project_id", "The scope 'project' requires the query parameter 'project_id'.")
	case scope == "key" && filter.KeyID == "":
		return "", apierror.InvalidRequest("missing_key_id", "key_id", "The scope 'key' requires the query parameter 'key_id'.")
	}
	return scope, nil
}

// visibleProject returns the project that a report is limited to: for the administrators
// of a project always their own, otherwise the one in the request, if any.
func visibleProject(c *gin.Context) (string, error) {
	wanted, err := endpoint.QueryText(c, "project_id")
	who := middleware.GetAuthContext(c)
	if err != nil || who.Mode != string(config.AuthModeProject) {
		return wanted, err
	}
	if wanted != "" && wanted != who.ProjectID {
		return "", otherProjects("project_id")
	}
	return who.ProjectID, nil
}

func otherProjects(param string) error {
	return apierror.NewError(http.StatusForbidden, "permission_error", "cross_project_scope_forbidden", param, "Administrators of a project can only see their own project.")
}

// byProvider adds up the models of each provider and puts the busiest provider first.
func byProvider(models []store.UsageSummaryRow) []store.UsageSummaryRow {
	var providers []store.UsageSummaryRow
	for _, model := range models {
		model.Key, _, _ = strings.Cut(model.Key, "/")
		index := slices.IndexFunc(providers, func(provider store.UsageSummaryRow) bool { return provider.Key == model.Key })
		if index < 0 {
			providers = append(providers, model)
			continue
		}
		provider := &providers[index]
		provider.Requests += model.Requests
		provider.InputTokens += model.InputTokens
		provider.OutputTokens += model.OutputTokens
		provider.CachedInputTokens += model.CachedInputTokens
		provider.CacheWriteTokens += model.CacheWriteTokens
		provider.TotalTokens += model.TotalTokens
		provider.CostUSD += model.CostUSD
		provider.Errors += model.Errors
		provider.ProviderLatencySumMs += model.ProviderLatencySumMs
		provider.TotalLatencySumMs += model.TotalLatencySumMs
	}
	slices.SortFunc(providers, func(a, b store.UsageSummaryRow) int {
		return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Key, b.Key))
	})
	return providers
}

// AuditEvents handles GET /v1/admin/audit-events, newest first.
func (h *Handler) AuditEvents(c *gin.Context) error {
	filter, limit, err := auditFilter(c)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	filter.Limit = limit + 1 // one more tells whether there is another page
	events, err := h.store.ListAuditEvents(ctx, filter)
	if err != nil {
		return endpoint.StoreError(ctx, err)
	}
	answer := endpoint.Page[store.AuditEvent]{Object: "list", Data: endpoint.Slice(events)}
	if len(events) > limit {
		last := events[limit-1]
		answer.Data, answer.HasMore, answer.NextCursor = events[:limit], true, endpoint.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}.String()
	}
	for index := range answer.Data {
		answer.Data[index].CreatedAt = answer.Data[index].CreatedAt.UTC()
	}
	c.JSON(http.StatusOK, answer)
	return nil
}

func auditFilter(c *gin.Context) (filter store.AuditFilter, limit int, err error) {
	if filter.ProjectID, err = visibleProject(c); err != nil {
		return filter, 0, err
	}
	if filter.ActorKeyID, err = endpoint.QueryText(c, "actor_key_id"); err != nil {
		return filter, 0, err
	}
	if filter.Kind, err = endpoint.QueryText(c, "kind"); err != nil {
		return filter, 0, err
	}
	if filter.ResourceType, err = endpoint.QueryText(c, "resource_type"); err != nil {
		return filter, 0, err
	}
	if filter.From, filter.To, err = endpoint.QueryRange(c); err != nil {
		return filter, 0, err
	}
	cursor, err := endpoint.QueryCursor(c, endpoint.Comparable)
	if err != nil {
		return filter, 0, err
	}
	if cursor != nil {
		filter.Before, filter.BeforeID = &cursor.CreatedAt, cursor.ID
	}
	limit, err = endpoint.QueryLimit(c, standardEvents, maxEvents)
	return filter, limit, err
}
