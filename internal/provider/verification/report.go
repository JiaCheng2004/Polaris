package verification

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/provider"
)

type Report struct {
	Counts    CountSummary      `json:"counts"`
	Providers []ProviderSummary `json:"providers"`
	Models    []ModelSummary    `json:"models"`
	Aliases   []RouteSummary    `json:"aliases"`
	Selectors []RouteSummary    `json:"selectors"`
	Warnings  []string          `json:"warnings,omitempty"`
	Problems  []string          `json:"problems,omitempty"`
}

type CountSummary struct {
	Strict  int `json:"strict"`
	OptIn   int `json:"opt_in"`
	Skipped int `json:"skipped"`
}

type ProviderSummary struct {
	Name           string       `json:"name"`
	RuntimeEnabled bool         `json:"runtime_enabled"`
	Counts         CountSummary `json:"counts"`
}

type ModelSummary struct {
	ID                string `json:"id"`
	Provider          string `json:"provider"`
	DisplayName       string `json:"display_name,omitempty"`
	Modality          string `json:"modality"`
	Status            string `json:"status,omitempty"`
	VerificationClass string `json:"verification_class,omitempty"`
	RuntimeEnabled    bool   `json:"runtime_enabled"`
}

type RouteSummary struct {
	Name              string `json:"name"`
	Kind              string `json:"kind"`
	ResolvesTo        string `json:"resolves_to,omitempty"`
	Provider          string `json:"provider,omitempty"`
	VerificationClass string `json:"verification_class,omitempty"`
	Status            string `json:"status,omitempty"`
}

// BuildReport describes every configured model and name. It works without
// provider credentials. A model without them is reported as disabled, and the
// names that lead to it are valid all the same. The warnings from loading the
// configuration become part of the report.
func BuildReport(cfg *config.Config, warnings []string) (Report, error) {
	configured, problems, err := provider.Configured(cfg)
	if err != nil {
		return Report{}, err
	}
	// Without routes, the running registry does not warn about names of models
	// that are only disabled.
	withoutRoutes := *cfg
	withoutRoutes.Routing = config.RoutingConfig{}
	running, omissions, err := provider.New(&withoutRoutes)
	if err != nil {
		return Report{}, err
	}

	report := Report{Warnings: slices.Concat(warnings, omissions), Problems: problems}
	byProvider := map[string]*CountSummary{}
	for name := range cfg.Providers {
		byProvider[name] = &CountSummary{}
	}
	for _, model := range configured.ListModels(false) {
		class := ClassOf(model)
		report.Counts.add(class)
		byProvider[model.Provider].add(class)
		_, err := running.Resolve(model.ID, "", nil)
		report.Models = append(report.Models, ModelSummary{
			ID:                model.ID,
			Provider:          model.Provider,
			DisplayName:       model.DisplayName,
			Modality:          string(model.Modality),
			Status:            model.Status,
			VerificationClass: string(class),
			RuntimeEnabled:    err == nil,
		})
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Providers)) {
		report.Providers = append(report.Providers, ProviderSummary{
			Name:           name,
			RuntimeEnabled: cfg.Providers[name].RuntimeEnabled(name),
			Counts:         *byProvider[name],
		})
	}
	report.Aliases = summarize(configured, "alias", slices.Sorted(maps.Keys(cfg.Routing.Aliases)))
	report.Selectors = summarize(configured, "selector", slices.Sorted(maps.Keys(cfg.Routing.Selectors)))
	return report, nil
}

// summarize leaves out names that lead to no model. The problems list them.
func summarize(configured *provider.Registry, kind string, names []string) []RouteSummary {
	var routes []RouteSummary
	for _, name := range names {
		resolution, err := configured.Resolve(name, "", nil)
		if err != nil {
			continue
		}
		routes = append(routes, RouteSummary{
			Name:              name,
			Kind:              kind,
			ResolvesTo:        resolution.Model.ID,
			Provider:          resolution.Model.Provider,
			VerificationClass: string(ClassOf(resolution.Model)),
			Status:            resolution.Model.Status,
		})
	}
	return routes
}

func (c *CountSummary) add(class Class) {
	switch class {
	case ClassStrict:
		c.Strict++
	case ClassOptIn:
		c.OptIn++
	case ClassSkipped:
		c.Skipped++
	}
}

// Valid reports whether every model can be served and every name leads to one.
func (r Report) Valid() bool {
	return len(r.Problems) == 0
}

func (r Report) JSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func (r Report) Text() string {
	var b strings.Builder
	section := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s\n", title)
		for _, line := range lines {
			fmt.Fprintf(&b, "  - %s\n", line)
		}
	}
	routes := func(summaries []RouteSummary) []string {
		var lines []string
		for _, route := range summaries {
			lines = append(lines, fmt.Sprintf("%s -> %s (%s)", route.Name, route.ResolvesTo, list(route.Status, route.VerificationClass)))
		}
		return lines
	}

	fmt.Fprintf(&b, "Polaris configured model verification\n\nCounts\n  strict:  %d\n  opt_in:  %d\n  skipped: %d\n",
		r.Counts.Strict, r.Counts.OptIn, r.Counts.Skipped)
	var providers, models []string
	for _, item := range r.Providers {
		providers = append(providers, fmt.Sprintf("%s [%s] strict=%d opt_in=%d skipped=%d",
			item.Name, state(item.RuntimeEnabled), item.Counts.Strict, item.Counts.OptIn, item.Counts.Skipped))
	}
	for _, item := range r.Models {
		models = append(models, fmt.Sprintf("%s (%s)",
			item.ID, list(item.Modality, item.Status, item.VerificationClass, state(item.RuntimeEnabled))))
	}
	section("Providers", providers)
	section("Models", models)
	section("Aliases", routes(r.Aliases))
	section("Selectors", routes(r.Selectors))
	section("Warnings", r.Warnings)
	section("Problems", r.Problems)
	return b.String()
}

// list leaves out what is unknown.
func list(facts ...string) string {
	return strings.Join(slices.DeleteFunc(facts, func(fact string) bool { return fact == "" }), ", ")
}

func state(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}
