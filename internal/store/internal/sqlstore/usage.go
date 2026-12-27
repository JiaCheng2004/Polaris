package sqlstore

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

const (
	costUSD    = `CAST(COALESCE(SUM(cost_nanos), 0) AS DOUBLE PRECISION) / 1000000000`
	usageSums  = `COUNT(*), COALESCE(SUM(total_tokens), 0), ` + costUSD
	costSource = `COALESCE(NULLIF(cost_source, ''), 'unknown')`
)

// GetUsage adds up the selected requests, in total and by day.
func (c Common) GetUsage(ctx context.Context, request store.UsageFilter) (store.UsageReport, error) {
	filter := usageFilter(request)
	report, err := c.usageTotals(ctx, filter)
	if err != nil {
		return store.UsageReport{}, err
	}
	report.ByDay, err = List(ctx, c.db, "add up usage by day", ScanDailyUsage,
		`SELECT `+c.day+`, `+usageSums+` FROM request_logs`+filter.Where()+` GROUP BY 1 ORDER BY 1`, filter.Args...)
	return report, err
}

// GetUsageByModel adds up the selected requests, in total and by model.
func (c Common) GetUsageByModel(ctx context.Context, request store.UsageFilter) (store.UsageReport, error) {
	filter := usageFilter(request)
	report, err := c.usageTotals(ctx, filter)
	if err != nil {
		return store.UsageReport{}, err
	}
	report.ByModel, err = List(ctx, c.db, "add up usage by model", ScanModelUsage,
		`SELECT model, `+usageSums+` FROM request_logs`+filter.Where()+` GROUP BY 1 ORDER BY 1`, filter.Args...)
	return report, err
}

func (c Common) usageTotals(ctx context.Context, filter *Filter) (store.UsageReport, error) {
	sources, err := List(ctx, c.db, "add up usage", ScanSourceUsage,
		`SELECT `+costSource+`, `+usageSums+` FROM request_logs`+filter.Where()+` GROUP BY 1`, filter.Args...)
	return UsageTotals(sources), err
}

// SummarizeUsage adds up the selected requests for each value of a dimension.
func (c Common) SummarizeUsage(ctx context.Context, request store.UsageFilter, dimension string) ([]store.UsageSummaryRow, error) {
	key, err := c.usageKey(dimension)
	if err != nil {
		return nil, err
	}
	filter := usageFilter(request)
	query := `SELECT ` + key + `, COUNT(*),
			COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0), COALESCE(SUM(cached_input_tokens), 0),
			COALESCE(SUM(cache_write_5m_tokens), 0) + COALESCE(SUM(cache_write_1h_tokens), 0),
			COALESCE(SUM(total_tokens), 0), ` + costUSD + `,
			COUNT(*) FILTER (WHERE status_code >= 400),
			COALESCE(SUM(provider_latency_ms), 0), COALESCE(SUM(total_latency_ms), 0)
		FROM request_logs` + filter.Where()
	switch dimension {
	case "":
	case "day":
		query += ` GROUP BY 1 ORDER BY 1`
	default:
		query += ` GROUP BY 1 ORDER BY 2 DESC, 1`
	}
	return List(ctx, c.db, "summarize usage", ScanUsageSummary, query, filter.Args...)
}

// usageKey returns the expression for a dimension. The caller's text never
// reaches the statement.
func (c Common) usageKey(dimension string) (string, error) {
	switch dimension {
	case "":
		return `'total'`, nil
	case "day":
		return c.day, nil
	case "model":
		return `model`, nil
	case "modality":
		return `modality`, nil
	case "token_source":
		return `COALESCE(NULLIF(token_source, ''), 'unavailable')`, nil
	case "cost_source":
		return costSource, nil
	case "status":
		return `CAST(status_code AS TEXT)`, nil
	case "error_type":
		return `COALESCE(NULLIF(error_type, ''), 'none')`, nil
	case "interface_family":
		return `COALESCE(NULLIF(interface_family, ''), 'unknown')`, nil
	default:
		return "", fmt.Errorf("unsupported usage dimension %q", dimension)
	}
}

func usageFilter(request store.UsageFilter) *Filter {
	filter := ProjectFilter(request.ProjectID)
	if request.KeyID != "" {
		filter.Add("key_id = %s", request.KeyID)
	}
	if request.Model != "" {
		filter.Add("model = %s", request.Model)
	}
	if request.Provider != "" {
		prefix := request.Provider + "/"
		filter.Add("substr(model, 1, %s) = %s", utf8.RuneCountInString(prefix), prefix)
	}
	if request.Modality != "" {
		filter.Add("modality = %s", string(request.Modality))
	}
	if request.From != nil {
		filter.Add("created_at >= %s", Time(*request.From))
	}
	if request.To != nil {
		filter.Add("created_at < %s", Time(*request.To))
	}
	return filter
}

// ListAuditEvents returns the newest events first.
func (c Common) ListAuditEvents(ctx context.Context, request store.AuditFilter) ([]store.AuditEvent, error) {
	filter := ProjectFilter(request.ProjectID)
	if request.ActorKeyID != "" {
		filter.Add("actor_key_id = %s", request.ActorKeyID)
	}
	if request.Kind != "" {
		filter.Add("kind = %s", request.Kind)
	}
	if request.ResourceType != "" {
		filter.Add("resource_type = %s", request.ResourceType)
	}
	if request.From != nil {
		filter.Add("created_at >= %s", Time(*request.From))
	}
	if request.To != nil {
		filter.Add("created_at < %s", Time(*request.To))
	}
	if request.Before != nil && request.BeforeID != "" {
		filter.Add("(created_at, id) < (%s, %s)", Time(*request.Before), request.BeforeID)
	}
	query := `SELECT id, COALESCE(CAST(project_id AS TEXT), ''), request_id, COALESCE(actor_key_id, ''), kind,
			resource_type, resource_id, metadata_json, created_at
		FROM audit_events` + filter.Where() +
		` ORDER BY created_at DESC, id DESC LIMIT ` + filter.Bind(AuditPage(request.Limit))
	return List(ctx, c.db, "list audit events", ScanAuditEvent, query, filter.Args...)
}
