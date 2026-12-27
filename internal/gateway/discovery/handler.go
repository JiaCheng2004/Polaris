// Package discovery serves what clients can learn about the configured models: their
// names, abilities, limits, and prices.
package discovery

import (
	"cmp"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
)

// Handler serves the lists of models.
type Handler struct{ runtime *gwruntime.Holder }

// New returns a Handler.
func New(runtime *gwruntime.Holder) *Handler { return &Handler{runtime: runtime} }

// Models handles GET /v1/models.
func (h *Handler) Models(c *gin.Context) error { return h.list(c, "list") }

// Capabilities handles GET /v1/model-capabilities, which has the same entries.
func (h *Handler) Capabilities(c *gin.Context) error { return h.list(c, "model_capabilities.list") }

func (h *Handler) list(c *gin.Context, object string) error {
	includeAliases, err := endpoint.QueryBool(c, "include_aliases")
	if err != nil {
		return err
	}
	snapshot, err := endpoint.Snapshot(c, h.runtime)
	if err != nil {
		return err
	}
	models := []model{}
	for _, listed := range snapshot.Registry.ListModels(includeAliases) {
		entry := model{Model: listed}
		if snapshot.Pricing != nil {
			if prices, ok := snapshot.Pricing.Lookup(cmp.Or(listed.ResolvesTo, listed.ID)); ok {
				entry.Billing, entry.Quota = describePrices(prices), describeQuota(prices)
			}
		}
		models = append(models, entry)
	}
	c.JSON(http.StatusOK, struct {
		Object  string                        `json:"object"`
		Data    []model                       `json:"data"`
		Routing provider.ModelRoutingMetadata `json:"routing"`
	}{object, models, snapshot.Registry.RoutingMetadata()})
	return nil
}

// model is an entry of the lists.
type model struct {
	provider.Model
	Billing *billing `json:"billing,omitempty"`
	Quota   *quota   `json:"quota,omitempty"`
}

// billing tells what a model costs. A rate of 0 means free; one that is missing is not
// known.
type billing struct {
	BillingMode     string                   `json:"billing_mode"`
	Unit            string                   `json:"unit"`
	Currency        string                   `json:"currency"`
	Source          string                   `json:"source,omitempty"`
	EffectiveFrom   string                   `json:"effective_from,omitempty"`
	EffectiveUntil  string                   `json:"effective_until,omitempty"`
	Notes           string                   `json:"notes,omitempty"`
	Rates           pricing.Rates            `json:"rates,omitempty"`
	TieredRates     []band                   `json:"tiered_rates,omitempty"` // by the length of the prompt
	Resolutions     map[string]pricing.Rates `json:"resolutions,omitempty"`
	Tiers           map[string]pricing.Rates `json:"tiers,omitempty"`
	Deployments     map[string]pricing.Rates `json:"deployments,omitempty"`
	AdditionalUnits map[string]float64       `json:"additional_units,omitempty"`
}

type band struct {
	ID    string        `json:"id,omitempty"`
	Range [2]int        `json:"range"`
	Rates pricing.Rates `json:"rates"`
}

func describePrices(entry pricing.Entry) *billing {
	described := &billing{
		BillingMode: cmp.Or(entry.BillingMode, "usage_based"), Unit: entry.BillingUnit(), Currency: cmp.Or(entry.Currency, "USD"),
		Source: entry.Source, EffectiveFrom: entry.EffectiveFrom, EffectiveUntil: entry.EffectiveUntil, Notes: entry.Notes,
		Rates: entry.Pricing, Resolutions: entry.Resolutions, Tiers: entry.Tiers, Deployments: entry.Deployments,
		AdditionalUnits: entry.AdditionalUnits,
	}
	for _, tier := range entry.TieredPricing {
		described.TieredRates = append(described.TieredRates, band(tier))
	}
	return described
}

// quota tells how much of a model the provider lets an account use.
type quota struct {
	QuotaBucket      string   `json:"quota_bucket,omitempty"`
	Unit             string   `json:"unit"`
	DailyLimit       *float64 `json:"daily_limit,omitempty"`
	ConcurrencyLimit *int     `json:"concurrency_limit,omitempty"`
}

func describeQuota(entry pricing.Entry) *quota {
	if entry.QuotaBucket == "" && entry.DailyLimit == nil && entry.ConcurrencyLimit == nil {
		return nil
	}
	return &quota{QuotaBucket: entry.QuotaBucket, Unit: entry.BillingUnit(), DailyLimit: entry.DailyLimit, ConcurrencyLimit: entry.ConcurrencyLimit}
}
