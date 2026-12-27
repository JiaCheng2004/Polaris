package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// AdminUsageParams selects and groups the requests of an [AdminUsageReport].
// The administrator of a project sees only that project.
type AdminUsageParams struct {
	Scope     string // global, project, key
	GroupBy   string // day, model, provider, modality, status, token_source, cost_source, error_type, interface_family
	ProjectID string
	KeyID     string
	Model     string
	Provider  string
	Modality  string
	From      *time.Time
	To        *time.Time
}

// AdminUsageReport is what the requests of a period have used, by groups.
type AdminUsageReport struct {
	From    string          `json:"from"`
	To      string          `json:"to"`
	Scope   string          `json:"scope"`
	GroupBy string          `json:"group_by"`
	Totals  AdminUsageRow   `json:"totals"`
	Rows    []AdminUsageRow `json:"rows"`
}

// AdminUsageRow is what the requests of one group have used.
type AdminUsageRow struct {
	Key                  string  `json:"key"` // of the group, such as the name of a model
	Requests             int64   `json:"requests"`
	InputTokens          int64   `json:"input_tokens"`
	OutputTokens         int64   `json:"output_tokens"`
	CachedInputTokens    int64   `json:"cached_input_tokens"`
	CacheWriteTokens     int64   `json:"cache_write_tokens"`
	TotalTokens          int64   `json:"total_tokens"`
	CostUSD              float64 `json:"cost_usd"`
	Errors               int64   `json:"errors"`
	AvgProviderLatencyMS float64 `json:"avg_provider_latency_ms"`
	AvgTotalLatencyMS    float64 `json:"avg_total_latency_ms"`
}

// ListAuditEventsParams selects a page of audit events.
type ListAuditEventsParams struct {
	ProjectID    string
	ActorKeyID   string
	Kind         string
	ResourceType string
	From         *time.Time
	To           *time.Time
	Limit        int
	Cursor       string
}

// AuditEventList is a page of audit events, the newest first. NextCursor
// selects the next page.
type AuditEventList struct {
	Object     string       `json:"object"`
	Data       []AuditEvent `json:"data"`
	HasMore    bool         `json:"has_more"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

// AuditEvent records an action of an administrator or of a key. MetadataJSON is
// a JSON object as text.
type AuditEvent struct {
	ID           string    `json:"id"`
	ProjectID    string    `json:"project_id"`
	RequestID    string    `json:"request_id"`
	ActorKeyID   string    `json:"actor_key_id"`
	Kind         string    `json:"kind"`
	ResourceType string    `json:"resource_type"`
	ResourceID   string    `json:"resource_id"`
	MetadataJSON string    `json:"metadata_json"`
	CreatedAt    time.Time `json:"created_at"`
}

// CachePurgeRequest selects the answers to delete. An empty member stands for
// all.
type CachePurgeRequest struct {
	Model   string `json:"model,omitempty"`
	Project string `json:"project,omitempty"`
}

// CachePurgeResponse says how many answers were deleted.
type CachePurgeResponse struct {
	Object string `json:"object"`
	Purged int64  `json:"purged"`
}

// GetAdminUsage returns usage aggregates visible to the authenticated
// principal. The server enforces production project scope.
func (c *Client) GetAdminUsage(ctx context.Context, params *AdminUsageParams) (*AdminUsageReport, error) {
	query := url.Values{}
	if params != nil {
		setQueryValue(query, "scope", params.Scope)
		setQueryValue(query, "group_by", params.GroupBy)
		setQueryValue(query, "project_id", params.ProjectID)
		setQueryValue(query, "key_id", params.KeyID)
		setQueryValue(query, "model", params.Model)
		setQueryValue(query, "provider", params.Provider)
		setQueryValue(query, "modality", params.Modality)
		setQueryTime(query, "from", params.From)
		setQueryTime(query, "to", params.To)
	}
	var response AdminUsageReport
	if err := c.doJSON(ctx, http.MethodGet, "/v1/admin/usage", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ListAuditEvents returns immutable control-plane audit records visible to the
// authenticated principal.
func (c *Client) ListAuditEvents(ctx context.Context, params *ListAuditEventsParams) (*AuditEventList, error) {
	query := url.Values{}
	if params != nil {
		if params.Limit < 0 || params.Limit > 100 {
			return nil, fmt.Errorf("limit must be between 1 and 100 when provided")
		}
		setQueryValue(query, "project_id", params.ProjectID)
		setQueryValue(query, "actor_key_id", params.ActorKeyID)
		setQueryValue(query, "kind", params.Kind)
		setQueryValue(query, "resource_type", params.ResourceType)
		setQueryTime(query, "from", params.From)
		setQueryTime(query, "to", params.To)
		if params.Limit > 0 {
			query.Set("limit", strconv.Itoa(params.Limit))
		}
		setQueryValue(query, "cursor", params.Cursor)
	}
	var response AuditEventList
	if err := c.doJSON(ctx, http.MethodGet, "/v1/admin/audit-events", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// PurgeSemanticCache removes evaluation semantic-cache entries visible to the
// authenticated principal. An empty or nil request purges every visible
// namespace.
func (c *Client) PurgeSemanticCache(ctx context.Context, req *CachePurgeRequest) (*CachePurgeResponse, error) {
	if req == nil {
		req = &CachePurgeRequest{}
	}
	var response CachePurgeResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/admin/cache/purge", nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// setQueryTime sends the exact time, because the last second counts as well.
func setQueryTime(query url.Values, name string, value *time.Time) {
	if value != nil {
		query.Set(name, value.UTC().Format(time.RFC3339Nano))
	}
}

func setQueryValue(query url.Values, name string, value string) {
	if value != "" {
		query.Set(name, value)
	}
}
