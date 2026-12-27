package provider

import (
	"cmp"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

// policy says which models qualify for a route, and which of them come first.
type policy struct {
	modality     modality.Modality // empty admits every modality
	capabilities []modality.Capability
	providers    allowlist // in order of preference
	excluded     []string  // providers
	statuses     allowlist
	classes      allowlist
	prefer       []string // names of models to choose before any other
	costTier     string
	latencyTier  string
}

func selectorPolicy(selector config.RoutingSelector) policy {
	return policy{modality: selector.Modality}.with(&modality.RoutingOptions{
		Providers:           selector.Providers,
		ExcludeProviders:    selector.ExcludeProviders,
		Capabilities:        selector.Capabilities,
		Statuses:            selector.Statuses,
		VerificationClasses: selector.VerificationClasses,
		Prefer:              selector.Prefer,
		CostTier:            selector.CostTier,
		LatencyTier:         selector.LatencyTier,
	})
}

// demanding adds what the endpoint requires of the model.
func (p policy) demanding(kind modality.Modality, capabilities []modality.Capability) policy {
	p.modality = cmp.Or(kind, p.modality)
	p.capabilities = slices.Concat(p.capabilities, capabilities)
	return p
}

// with applies hints on top of the policy. They can reorder and reduce the
// models that qualify, but not add any.
func (p policy) with(hints *modality.RoutingOptions) policy {
	if hints == nil {
		return p
	}
	p.capabilities = slices.Concat(p.capabilities, hints.Capabilities)
	p.providers = p.providers.narrow(hints.Providers)
	p.excluded = slices.Concat(p.excluded, trimmed(hints.ExcludeProviders))
	p.statuses = p.statuses.narrow(hints.Statuses)
	p.classes = p.classes.narrow(hints.VerificationClasses)
	p.prefer = slices.Concat(trimmed(hints.Prefer), p.prefer)
	p.costTier = cmp.Or(strings.TrimSpace(hints.CostTier), p.costTier)
	p.latencyTier = cmp.Or(strings.TrimSpace(hints.LatencyTier), p.latencyTier)
	return p
}

// allowlist admits the values that it contains. A nil list admits every value,
// whereas an empty one, left over when two lists contradict, admits none.
type allowlist []string

func (l allowlist) admits(value string) bool {
	return l == nil || slices.Contains(l, value)
}

// narrow returns the wanted values that the list admits, in their own order.
// Wanting nothing in particular keeps the list.
func (l allowlist) narrow(wanted []string) allowlist {
	if len(wanted) == 0 {
		return l
	}
	return slices.DeleteFunc(trimmed(wanted), func(value string) bool { return !l.admits(value) })
}

func trimmed(values []string) []string {
	result := make([]string, len(values))
	for index, value := range values {
		result[index] = strings.TrimSpace(value)
	}
	return result
}

func (p policy) admits(model *Model) bool {
	return (p.modality == "" || model.Modality == p.modality) &&
		p.providers.admits(model.Provider) &&
		!slices.Contains(p.excluded, model.Provider) &&
		p.statuses.admits(model.Status) &&
		p.classes.admits(model.VerificationClass) &&
		!slices.ContainsFunc(p.capabilities, func(needed modality.Capability) bool {
			return !slices.Contains(model.Capabilities, needed)
		})
}

// choose returns the best of the candidates that the policy admits, or nil.
func (r *Registry) choose(candidates []*Model, p policy) *Model {
	for _, name := range p.prefer {
		preferred := slices.DeleteFunc(slices.Clone(r.named(name)), func(model *Model) bool {
			return !slices.Contains(candidates, model)
		})
		if best := p.best(preferred); best != nil {
			return best
		}
	}
	return p.best(candidates)
}

func (p policy) best(candidates []*Model) *Model {
	var best *Model
	for _, candidate := range candidates {
		if p.admits(candidate) && (best == nil || p.compare(candidate, best) < 0) {
			best = candidate
		}
	}
	return best
}

func (p policy) compare(a, b *Model) int {
	return cmp.Or(
		cmp.Compare(slices.Index(p.providers, a.Provider), slices.Index(p.providers, b.Provider)),
		cmp.Compare(tierRank(a.CostTier, p.costTier), tierRank(b.CostTier, p.costTier)),
		cmp.Compare(tierRank(a.LatencyTier, p.latencyTier), tierRank(b.LatencyTier, p.latencyTier)),
		cmp.Compare(a.FamilyPriority, b.FamilyPriority),
		cmp.Compare(rank(a.VerificationClass, "strict", "opt_in", "skipped"), rank(b.VerificationClass, "strict", "opt_in", "skipped")),
		cmp.Compare(rank(a.Status, "ga", "preview", "experimental"), rank(b.Status, "ga", "preview", "experimental")),
		strings.Compare(a.ID, b.ID),
	)
}

// tierRank orders the tier that was asked for before other ones, and those
// before models without a tier.
func tierRank(tier, wanted string) int {
	switch {
	case wanted == "" || tier == wanted:
		return 0
	case tier != "":
		return 1
	default:
		return 2
	}
}

// rank returns the position of value in order, and the last one if it is absent.
func rank(value string, order ...string) int {
	if index := slices.Index(order, value); index >= 0 {
		return index
	}
	return len(order)
}
