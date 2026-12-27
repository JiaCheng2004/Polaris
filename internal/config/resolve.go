package config

import (
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/provider/catalog"
)

// providerSource is an entry of providers as written.
type providerSource struct {
	ProviderConnection
	Enabled            bool                     `yaml:"enabled"`
	PricingTier        string                   `yaml:"billing.tier"`
	PricingDeployment  string                   `yaml:"billing.deployment"`
	CleanupAuthorities []ProviderConnection     `yaml:"cleanup_authorities"`
	RuntimeAuthorities []runtimeAuthoritySource `yaml:"runtime_authorities"`
	Models             modelSelection           `yaml:"models"`
}

// runtimeAuthoritySource is an entry of runtime_authorities as written.
type runtimeAuthoritySource struct {
	ProviderConnection
	RetainUntil string         `yaml:"retain_until"`
	Models      modelSelection `yaml:"models"`
}

// modelSelection lists the models of a provider. An override stays undecoded
// until the catalog entry that it changes is known.
type modelSelection struct {
	Use       []string         `yaml:"use"`
	Overrides map[string]*node `yaml:"overrides"`
}

// resolver turns the providers section into its final form with the help of the
// model catalog.
type resolver struct {
	decoder *decoder
	report  *report
	catalog *catalog.Catalog
	// layers tells which of two files is laid over the other.
	layers map[string]int
	now    time.Time
	// disabled holds the providers that are switched off with enabled: false.
	disabled map[string]bool
}

func (r *resolver) providers(sources map[string]providerSource) map[string]ProviderConfig {
	r.disabled = map[string]bool{}
	providers := make(map[string]ProviderConfig, len(sources))
	for name, source := range sources {
		path := join("providers", name)
		r.disabled[name] = !source.Enabled && r.report.written(join(path, "enabled"))
		if r.disabled[name] || !source.hasCredentials() {
			// The shipped files name the variables of all providers, and few use them all.
			r.report.forget(join(path, "credentials"))
		}
		if r.disabled[name] {
			r.checkOverrides(join(path, "models"), source.Models)
			for index, authority := range source.RuntimeAuthorities {
				r.checkOverrides(join(item(join(path, "runtime_authorities"), index), "models"), authority.Models)
			}
			continue
		}
		r.checkBilling(join(path, "billing"), source)
		r.require(path, "models")
		r.requireItems(join(path, "cleanup_authorities"), len(source.CleanupAuthorities), "deployment_id", "credentials")
		providers[name] = ProviderConfig{
			ProviderConnection: source.ProviderConnection,
			PricingTier:        source.PricingTier,
			PricingDeployment:  source.PricingDeployment,
			CleanupAuthorities: source.CleanupAuthorities,
			RuntimeAuthorities: r.runtimeAuthorities(name, join(path, "runtime_authorities"), source.RuntimeAuthorities),
			Models:             r.models(name, join(path, "models"), source.Models),
		}
	}
	return providers
}

// checkBilling rejects selectors that are present but say nothing. They would
// look like absent ones, and requests would be charged at the standard rates.
func (r *resolver) checkBilling(path string, source providerSource) {
	written := 0
	check := func(key, value string) {
		path := join(path, key)
		if !r.report.written(path) {
			return
		}
		written++
		if value == "" {
			r.report.fail(path, r.report.locate(path), "must not be empty")
		}
	}
	check("tier", source.PricingTier)
	check("deployment", source.PricingDeployment)
	if written == 0 && r.report.written(path) {
		r.report.reject(path, "must set tier or deployment")
	}
}

func (r *resolver) runtimeAuthorities(provider, path string, sources []runtimeAuthoritySource) []ProviderRuntimeAuthorityConfig {
	r.requireItems(path, len(sources), "deployment_id", "retain_until", "credentials", "models")
	var authorities []ProviderRuntimeAuthorityConfig
	for index, source := range sources {
		path := item(path, index)
		authority := ProviderRuntimeAuthorityConfig{
			ProviderConnection: source.ProviderConnection,
			RetainUntil:        source.RetainUntil,
			Models:             r.models(provider, join(path, "models"), source.Models),
		}
		if authority.Expired(r.now) {
			// An expired entry must not stop a process that restarts after the
			// cut-off, when nobody may be there to edit the file.
			r.report.warn(path, "expired at %s and is ignored; remove it", authority.RetainUntil)
			continue
		}
		authorities = append(authorities, authority)
	}
	return authorities
}

// models completes the selected models from the catalog. Without a use list, the
// models with overrides are selected.
func (r *resolver) models(provider, path string, selection modelSelection) map[string]ModelConfig {
	names, overrides := selection.Use, join(path, "overrides")
	if names == nil {
		names = slices.Sorted(maps.Keys(selection.Overrides))
	}
	models := make(map[string]ModelConfig, len(names))
	for index, name := range names {
		selected, override := item(join(path, "use"), index), join(overrides, name)
		if selection.Use == nil {
			selected = override
		}
		if name == "" {
			r.report.reject(selected, "must be the name of a model")
			continue
		}
		if slices.Contains(names[:index], name) {
			r.report.reject(selected, "is a duplicate of %q", name)
			continue
		}
		model := catalogModel(r.catalog, provider, name)
		if settings := selection.Overrides[name]; settings != nil {
			r.override(&model, override, settings)
		} else {
			r.report.place(override, r.report.locate(selected))
		}
		if model.Modality == "" && !r.report.isUnusable(join(override, "modality")) {
			r.report.reject(selected, "names %s, which is not in the provider catalog and must define overrides.%s.modality%s",
				name, name, didYouMean(name, r.catalogNames(provider)))
			r.report.unusable[override] = true
		}
		models[name] = model
	}
	for name, settings := range selection.Overrides {
		if _, used := models[name]; !used {
			r.checkUnusedOverride(join(path, "use"), join(overrides, name), name, settings, models)
		}
	}
	return models
}

// override lays the settings of an override over a model.
func (r *resolver) override(model *ModelConfig, path string, settings *node) {
	r.decoder.decode(path, settings, reflect.ValueOf(model).Elem())
}

// checkOverrides finds mistakes in the overrides of a disabled provider, whose
// models are not completed.
func (r *resolver) checkOverrides(path string, selection modelSelection) {
	for name, settings := range selection.Overrides {
		r.override(&ModelConfig{}, join(join(path, "overrides"), name), settings)
	}
}

// checkUnusedOverride reports an override for a model that the use list lacks. A
// file may shorten the list of a file that it imports, and then the overrides of
// the other models are left over on purpose. Anything else is a mistake.
func (r *resolver) checkUnusedOverride(use, path, name string, settings *node, models map[string]ModelConfig) {
	r.override(&ModelConfig{}, path, settings)
	if r.layers[settings.at.file] >= r.layers[r.report.locate(use).file] {
		r.report.fail(path, settings.at, "has no effect because %s does not list the model%s", use, didYouMean(name, slices.Collect(maps.Keys(models))))
	}
}

// catalogModel returns the catalog values of a model, or an empty model.
func catalogModel(models *catalog.Catalog, provider, name string) ModelConfig {
	entry, _ := models.Lookup(provider + "/" + name)
	return ModelConfig{
		Modality:         entry.Modality,
		Capabilities:     slices.Clone(entry.Capabilities),
		ContextWindow:    entry.ContextWindow,
		MaxOutputTokens:  entry.MaxOutputTokens,
		OutputFormats:    slices.Clone(entry.OutputFormats),
		MinDurationMs:    entry.MinDurationMs,
		MaxDurationMs:    entry.MaxDurationMs,
		SampleRatesHz:    slices.Clone(entry.SampleRatesHz),
		Dimensions:       entry.Dimensions,
		Endpoint:         entry.Endpoint,
		MaxDuration:      entry.MaxDuration,
		AllowedDurations: slices.Clone(entry.AllowedDurations),
		AspectRatios:     slices.Clone(entry.AspectRatios),
		Resolutions:      slices.Clone(entry.Resolutions),
		Cancelable:       entry.Cancelable,
		Voices:           slices.Clone(entry.Voices),
		Formats:          slices.Clone(entry.Formats),
		SessionTTL:       entry.SessionTTL,
	}
}

func (r *resolver) catalogNames(provider string) []string {
	var names []string
	for _, entry := range r.catalog.Entries() {
		if entry.Provider == provider {
			names = append(names, entry.ModelID)
		}
	}
	return names
}

// require reports keys that are missing from the section at path.
func (r *resolver) require(path string, keys ...string) {
	for _, key := range keys {
		if path := join(path, key); !r.report.written(path) && !r.report.isUnusable(path) {
			r.report.fail(path, r.report.locate(path), "is required")
		}
	}
}

// requireItems checks a list that has a purpose only when it has entries, and
// the keys that every entry must have.
func (r *resolver) requireItems(path string, count int, keys ...string) {
	if count == 0 && r.report.written(path) {
		r.report.reject(path, "must be a non-empty list")
	}
	for index := range count {
		r.require(item(path, index), keys...)
	}
}
