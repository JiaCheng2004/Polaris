package client

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// UsageParams selects the requests of a [UsageReport]. By default these are the
// ones of the last 30 days.
type UsageParams struct {
	From     *time.Time
	To       *time.Time
	Model    string
	Modality string
	GroupBy  string // day, model
}

// UsageReport is what a key has used in a period. CostSourceBreakdown counts
// the requests by the way in which their cost was found, such as "table" for
// the price table.
type UsageReport struct {
	From                string           `json:"from"`
	To                  string           `json:"to"`
	TotalRequests       int64            `json:"total_requests"`
	TotalTokens         int64            `json:"total_tokens"`
	TotalCostUSD        float64          `json:"total_cost_usd"`
	CostSourceBreakdown map[string]int64 `json:"cost_source_breakdown,omitempty"`
	ByDay               []DailyUsage     `json:"by_day,omitempty"`
	ByModel             []ModelUsage     `json:"by_model,omitempty"`
}

// DailyUsage is what a key has used on one day.
type DailyUsage struct {
	Date     string  `json:"date"`
	Requests int64   `json:"requests"`
	Tokens   int64   `json:"tokens"`
	CostUSD  float64 `json:"cost_usd"`
}

// ModelUsage is what a key has used of one model.
type ModelUsage struct {
	Model    string  `json:"model"`
	Requests int64   `json:"requests"`
	Tokens   int64   `json:"tokens"`
	CostUSD  float64 `json:"cost_usd"`
}

// GetUsage retrieves the usage.
func (c *Client) GetUsage(ctx context.Context, params *UsageParams) (*UsageReport, error) {
	query := url.Values{}
	if params != nil {
		setQueryTime(query, "from", params.From)
		setQueryTime(query, "to", params.To)
		setQueryValue(query, "model", params.Model)
		setQueryValue(query, "modality", params.Modality)
		setQueryValue(query, "group_by", params.GroupBy)
	}

	var response UsageReport
	if err := c.doJSON(ctx, http.MethodGet, "/v1/usage", query, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}
