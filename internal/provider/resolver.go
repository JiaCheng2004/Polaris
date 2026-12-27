package provider

import (
	"fmt"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const (
	routeAlias    = "alias"
	routeFamily   = "family"
	routeSelector = "selector"
)

// route leads from a name to the models that it can stand for.
type route struct {
	kind   string   // alias, family, or selector
	models []*Model // one for an alias
	policy policy   // what a selector demands
}

// ModeExact is the Mode of a Resolution for the ID of a model.
const ModeExact = "exact"

// Resolution is the model that was chosen for a requested name.
type Resolution struct {
	Model Model
	Mode  string // ModeExact, alias, family, selector, or request_hint

	conditions policy // for the model and its fallbacks
}

// addRoutes gives models their other names. A name has one meaning: that of a
// canonical ID, else the one the operator configured, else that of the catalog.
func (b *builder) addRoutes(routing config.RoutingConfig) {
	r := b.registry
	for alias, target := range inOrder(routing.Aliases) {
		model, available := r.models[target]
		if !available {
			b.warn("alias %s points to unavailable model %s", alias, target)
		} else if !r.addRoute(alias, route{kind: routeAlias, models: []*Model{model}}) {
			b.warn("alias %s conflicts with an existing model id and was skipped", alias)
		}
	}
	all := r.sortedModels()
	for name, selector := range inOrder(routing.Selectors) {
		candidate := route{kind: routeSelector, models: all, policy: selectorPolicy(selector)}
		if candidate.policy.best(all) == nil {
			b.warn("selector %s did not match any enabled model and was skipped", name)
		} else if !r.addRoute(name, candidate) {
			b.warn("selector %s conflicts with an existing alias or model id and was skipped", name)
		}
	}
	b.addCatalogRoutes(func(name string) bool {
		_, alias := routing.Aliases[name]
		_, selector := routing.Selectors[name]
		return alias || selector
	})

	for name, selector := range inOrder(routing.Selectors) {
		for _, preferred := range selector.Prefer {
			if len(r.named(strings.TrimSpace(preferred))) == 0 {
				b.warn("selector %s prefers %s, which is not available", name, preferred)
			}
		}
	}
	for _, rule := range routing.Fallbacks {
		if _, available := r.models[rule.From]; !available {
			continue
		}
		for _, target := range rule.To {
			if _, available := r.models[target]; available {
				r.fallbacks[rule.From] = append(r.fallbacks[rule.From], target)
			}
		}
	}
	r.discovery = r.discover(routing)
}

// addCatalogRoutes adds the names that the catalog knows: the aliases of each
// model, and the families that group the variants of a model across providers.
//
// A name that the operator configured is never among them, even if its model is
// unavailable. Requests for it would otherwise reach a model that the operator
// did not choose.
func (b *builder) addCatalogRoutes(configured func(name string) bool) {
	r := b.registry
	add := func(name string, added route) {
		if !configured(name) {
			r.addRoute(name, added)
		}
	}
	families := map[string][]*Model{}
	for _, model := range r.sortedModels() {
		entry, _ := b.catalog.Lookup(model.ID)
		for _, alias := range entry.Aliases {
			add(alias, route{kind: routeAlias, models: []*Model{model}})
		}
		if model.FamilyID != "" {
			families[model.FamilyID] = append(families[model.FamilyID], model)
		}
	}
	for familyID, variants := range inOrder(families) {
		family, _ := b.catalog.Family(familyID)
		for _, name := range append(slices.Clone(family.Aliases), familyID) {
			add(name, route{kind: routeFamily, models: variants})
		}
	}
}

// addRoute reports whether the name was still free.
func (r *Registry) addRoute(name string, added route) bool {
	_, isModel := r.models[name]
	_, isRoute := r.routes[name]
	if isModel || isRoute {
		return false
	}
	r.routes[name] = added
	if added.kind == routeAlias {
		model := added.models[0]
		model.Aliases = append(model.Aliases, name)
		slices.Sort(model.Aliases)
	}
	return true
}

func (r *Registry) sortedModels() []*Model {
	models := make([]*Model, 0, len(r.models))
	for _, model := range inOrder(r.models) {
		models = append(models, model)
	}
	return models
}

// Resolve chooses the model for a requested name.
//
// A canonical ID or an alias stands for one model, and the request gets that
// model or an error. For a family or a selector, the best of the models that
// have the modality and capabilities is chosen. Hints narrow this choice, and that
// of fallbacks for every name; they may be nil. An empty kind admits every modality.
func (r *Registry) Resolve(name string, kind modality.Modality, hints *modality.RoutingOptions, capabilities ...modality.Capability) (Resolution, error) {
	found, ok := r.routes[name]
	conditions := found.policy.demanding(kind, capabilities).with(hints)
	if model, ok := r.models[name]; ok {
		return pinned(model, ModeExact, conditions, kind, capabilities)
	}
	switch {
	case !ok && strings.Contains(name, "/"):
		return Resolution{}, fmt.Errorf("%w: %s", ErrUnknownModel, name)
	case !ok:
		return Resolution{}, fmt.Errorf("%w: %s", ErrUnknownAlias, name)
	case found.kind == routeAlias:
		return pinned(found.models[0], routeAlias, conditions, kind, capabilities)
	}

	model := r.choose(found.models, conditions)
	if model == nil {
		return Resolution{}, fmt.Errorf("%w: %s", ErrRouteNotResolved, name)
	}
	mode := found.kind
	if !hints.Empty() {
		mode = "request_hint"
	}
	return Resolution{Model: *model, Mode: mode, conditions: conditions}, nil
}

func pinned(model *Model, mode string, conditions policy, kind modality.Modality, capabilities []modality.Capability) (Resolution, error) {
	if kind != "" && model.Modality != kind {
		return Resolution{}, fmt.Errorf("%w: requested %s got %s", ErrModalityMismatch, kind, model.Modality)
	}
	for _, capability := range capabilities {
		if !slices.Contains(model.Capabilities, capability) {
			return Resolution{}, fmt.Errorf("%w: %s", ErrCapabilityMissing, capability)
		}
	}
	return Resolution{Model: *model, Mode: mode, conditions: conditions}, nil
}

// named returns the models that a name stands for. A selector has none of its
// own, so preferring one has no effect.
func (r *Registry) named(name string) []*Model {
	if model, ok := r.models[name]; ok {
		return []*Model{model}
	}
	if found := r.routes[name]; found.kind != routeSelector {
		return found.models
	}
	return nil
}

// Fallbacks returns the models to try after the chosen one, in order. Whoever rules
// out a provider for a request, or for a selector, does not get it as a fallback.
func (r *Registry) Fallbacks(chosen Resolution) []string {
	var fallbacks []string
	for _, id := range r.fallbacks[chosen.Model.ID] {
		if chosen.conditions.admits(r.models[id]) {
			fallbacks = append(fallbacks, id)
		}
	}
	return fallbacks
}
