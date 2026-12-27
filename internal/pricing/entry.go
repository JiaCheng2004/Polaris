package pricing

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Entry is what a price file says about a model. Only the rates are used to compute
// costs. Discovery shows all of it to callers.
type Entry struct {
	Source         string `yaml:"source,omitempty"` // where the provider publishes the prices
	EffectiveFrom  string `yaml:"effective_from,omitempty"`
	EffectiveUntil string `yaml:"effective_until,omitempty"`
	Currency       string `yaml:"currency,omitempty"` // USD
	Notes          string `yaml:"notes,omitempty"`

	// Pricing applies to prompts of any length, TieredPricing by their length. An
	// entry has one of them.
	Pricing       Rates  `yaml:"pricing,omitempty"`
	TieredPricing []Band `yaml:"tiered_pricing,omitempty"`

	// Resolutions changes the rates for videos of a resolution, such as 4k, Tiers
	// for a service tier of the provider, and Deployments for a deployment, such as
	// a region, that is billed differently.
	Resolutions map[string]Rates `yaml:"resolutions,omitempty"`
	Tiers       map[string]Rates `yaml:"tiers,omitempty"`
	Deployments map[string]Rates `yaml:"deployments,omitempty"`

	BillingMode      string             `yaml:"billing_mode,omitempty"`
	Unit             string             `yaml:"unit,omitempty"`
	QuotaBucket      string             `yaml:"quota_bucket,omitempty"`
	DailyLimit       *float64           `yaml:"daily_limit,omitempty"`
	ConcurrencyLimit *int               `yaml:"concurrency_limit,omitempty"`
	AdditionalUnits  map[string]float64 `yaml:"additional_units,omitempty"` // services that the gateway does not offer, such as web searches
}

// Band holds the rates for prompts longer than the first number of its range and
// up to the second. If that is zero there is no upper limit.
type Band struct {
	ID    string `yaml:"id,omitempty"`
	Range [2]int `yaml:"range"`
	Rates Rates  `yaml:",inline"`
}

func (b Band) name() string {
	if b.ID != "" {
		return b.ID
	}
	return fmt.Sprintf("%d-%d", b.Range[0], b.Range[1])
}

// rates returns the prices that apply to a request, and the band they are from.
func (e Entry) rates(req EstimateRequest) (rates Rates, band string) {
	rates = e.Pricing
	for i, candidate := range e.TieredPricing {
		if req.InputTokens <= candidate.Range[1] || i == len(e.TieredPricing)-1 {
			rates, band = candidate.Rates, candidate.name()
			break
		}
	}
	for _, override := range []Rates{e.Resolutions[strings.ToLower(req.VideoResolution)], e.Tiers[req.Tier], e.Deployments[req.Deployment]} {
		if override != nil {
			rates = rates.with(override)
		}
	}
	return rates, band
}

// Charges reports whether the rate costs something, under any circumstances.
func (e Entry) Charges(rate string) bool {
	for rates := range e.all() {
		if rates[rate] > 0 {
			return true
		}
	}
	return false
}

// BillingUnit returns by what the model charges in the first place.
func (e Entry) BillingUnit() string {
	if e.Unit != "" {
		return e.Unit
	}
	for _, unit := range []string{"token", "call", "second", "character", "image"} {
		for rates := range e.all() {
			for name := range rates {
				if unitOf[name] == unit {
					return unit
				}
			}
		}
	}
	return "unknown"
}

// all returns every set of rates and overrides of the entry.
func (e Entry) all() iter.Seq[Rates] {
	return func(yield func(Rates) bool) {
		if !yield(e.Pricing) {
			return
		}
		for _, band := range e.TieredPricing {
			if !yield(band.Rates) {
				return
			}
		}
		for _, overrides := range []map[string]Rates{e.Resolutions, e.Tiers, e.Deployments} {
			for _, rates := range overrides {
				if !yield(rates) {
					return
				}
			}
		}
	}
}

var (
	billingModes      = []string{"", "usage_based", "token_plan", "credit", "quota", "unknown"}
	resolutionPattern = regexp.MustCompile(`^[1-9][0-9]*[kp]$`)
	tierPattern       = regexp.MustCompile(`^(batch|flex|priority|standard)$`)
	deploymentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
)

func (e Entry) validate() error {
	if !slices.Contains(billingModes, e.BillingMode) {
		return fmt.Errorf("billing_mode %q is invalid", e.BillingMode)
	}
	if e.Currency != "" && !strings.EqualFold(e.Currency, "USD") {
		return fmt.Errorf("currency %q is not supported: all prices are in USD", e.Currency)
	}
	if err := validatePeriod(e.EffectiveFrom, e.EffectiveUntil); err != nil {
		return err
	}
	if e.DailyLimit != nil {
		if err := validateRate("daily_limit", *e.DailyLimit); err != nil {
			return err
		}
	}
	if e.ConcurrencyLimit != nil && *e.ConcurrencyLimit < 0 {
		return errors.New("concurrency_limit must not be negative")
	}

	switch {
	case e.Pricing != nil && e.TieredPricing != nil:
		return errors.New("pricing and tiered_pricing exclude each other")
	case e.TieredPricing != nil:
		if err := validateBands(e.TieredPricing); err != nil {
			return err
		}
	default:
		if err := e.Pricing.validate(); err != nil {
			return fmt.Errorf("pricing: %w", err)
		}
	}
	for _, kind := range []struct {
		name      string
		overrides map[string]Rates
		keys      *regexp.Regexp
		expected  string
	}{
		{"resolutions", e.Resolutions, resolutionPattern, "a resolution in lower case, such as 1080p or 4k"},
		{"tiers", e.Tiers, tierPattern, "one of batch, flex, priority, standard"},
		{"deployments", e.Deployments, deploymentPattern, "at most 128 letters, digits, and . _ : / - characters"},
	} {
		for _, key := range slices.Sorted(maps.Keys(kind.overrides)) {
			if !kind.keys.MatchString(key) {
				return fmt.Errorf("%s: %q must be %s", kind.name, key, kind.expected)
			}
			if err := kind.overrides[key].validateOverride(); err != nil {
				return fmt.Errorf("%s.%s: %w", kind.name, key, err)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(e.AdditionalUnits)) {
		if err := validateRate(name, e.AdditionalUnits[name]); err != nil {
			return fmt.Errorf("additional_units: %w", err)
		}
	}
	return nil
}

// validateBands requires bands that cover every length once.
func validateBands(bands []Band) error {
	if len(bands) == 0 {
		return errors.New("tiered_pricing must not be empty")
	}
	covered := 0
	for i, band := range bands {
		start, end := band.Range[0], band.Range[1]
		last := i == len(bands)-1
		if start != covered {
			return fmt.Errorf("tiered_pricing[%d].range must begin at %d", i, covered)
		}
		if end <= start && (!last || end != 0) {
			return fmt.Errorf("tiered_pricing[%d].range must end above %d; only the last range can be unlimited (0)", i, start)
		}
		if err := band.Rates.validate(); err != nil {
			return fmt.Errorf("tiered_pricing[%d]: %w", i, err)
		}
		covered = end
	}
	return nil
}

func validatePeriod(from, until string) error {
	var dates [2]time.Time
	for i, text := range []string{from, until} {
		if text == "" {
			continue
		}
		date, err := time.Parse(time.DateOnly, text)
		if err != nil {
			return fmt.Errorf("effective_from and effective_until must be dates such as 2026-12-31, not %q", text)
		}
		dates[i] = date
	}
	if until != "" && dates[1].Before(dates[0]) {
		return errors.New("effective_until must not be before effective_from")
	}
	return nil
}
