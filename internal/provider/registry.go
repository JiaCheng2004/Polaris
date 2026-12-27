// Package provider connects the gateway to model providers.
//
// A Registry holds the models that a configuration enables, the names under
// which requests may ask for them, and the adapters that reach them.
package provider

import (
	"cmp"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider/catalog"
	"github.com/JiaCheng2004/Polaris/internal/transport"
)

var (
	ErrUnknownAlias                     = errors.New("unknown alias")
	ErrUnknownModel                     = errors.New("unknown model")
	ErrRouteNotResolved                 = errors.New("route not resolved")
	ErrModalityMismatch                 = errors.New("modality mismatch")
	ErrCapabilityMissing                = errors.New("capability missing")
	ErrAdapterMissing                   = errors.New("adapter missing")
	ErrOperationIneligible              = errors.New("provider operation is ineligible")
	ErrContinuationAuthorityUnavailable = errors.New("provider continuation authority unavailable")
)

// EvaluationConnectionDeploymentID identifies the connection of a provider for
// which no deployment_id is configured.
const EvaluationConnectionDeploymentID = "evaluation-unscoped"

// mediaTimeout bounds the download of one image that a client refers to by URL.
const mediaTimeout = 30 * time.Second

// Registry is built from one configuration and never changes, so requests can
// use it concurrently. A new configuration takes effect with a new registry.
type Registry struct {
	models        map[string]*Model
	adapters      map[string]adapters // by model ID
	routes        map[string]route    // by any other name of a model
	fallbacks     map[string][]string // by model ID
	certification certification
	fileHandles   fileHandles
	active        map[string]string // the deployment ID of the connection to each provider
	retained      map[connectionKey]retainedConnection
	discovery     discovery
}

// New connects to every provider that the configuration enables. It fails when
// a setting cannot be honored, and otherwise reports each part of the
// configuration that it had to leave out as a warning.
func New(cfg *config.Config) (*Registry, []string, error) {
	b, err := newBuilder(cfg)
	if err != nil {
		return nil, nil, err
	}
	if err := b.loadManifests(cfg.Manifests); err != nil {
		return nil, nil, err
	}
	for providerName, settings := range inOrder(cfg.Providers) {
		if err := b.addProvider(providerName, settings); err != nil {
			return nil, nil, fmt.Errorf("configure provider %s: %w", providerName, err)
		}
	}
	if len(b.incomplete) > 0 {
		b.warn("providers without complete credentials are switched off: %s", strings.Join(b.incomplete, ", "))
	}
	b.addRoutes(cfg.Routing)
	return b.registry, b.warnings, nil
}

// Configured returns a registry of all models in the configuration, including
// those whose provider lacks credentials. It has no adapters. A tool can use it
// to judge a configuration without the secrets that belong to it. The warnings
// are about names that would lead to no model even with every credential.
func Configured(cfg *config.Config) (*Registry, []string, error) {
	b, err := newBuilder(cfg)
	if err != nil {
		return nil, nil, err
	}
	for providerName, settings := range cfg.Providers {
		for modelName, model := range settings.Models {
			b.registry.add(newModel(b.catalog, providerName, modelName, model), adapters{})
		}
	}
	b.addRoutes(cfg.Routing)
	return b.registry, b.warnings, nil
}

type builder struct {
	registry   *Registry
	catalog    *catalog.Catalog
	connectors map[string]connector
	media      *transport.SSRFClient
	incomplete []string // providers whose credentials are missing
	warnings   []string
}

func newBuilder(cfg *config.Config) (*builder, error) {
	models, err := catalog.Default()
	if err != nil {
		return nil, fmt.Errorf("load provider catalog: %w", err)
	}
	return &builder{
		registry: &Registry{
			models:      map[string]*Model{},
			adapters:    map[string]adapters{},
			routes:      map[string]route{},
			fallbacks:   map[string][]string{},
			fileHandles: newFileHandles(cfg.Files.Lifecycle),
			active:      map[string]string{},
			retained:    map[connectionKey]retainedConnection{},
		},
		catalog:    models,
		connectors: connectors(),
		media:      transport.NewSSRFClient(cfg.Files.SSRF, mediaTimeout, nil),
	}, nil
}

func (b *builder) warn(format string, args ...any) {
	b.warnings = append(b.warnings, fmt.Sprintf(format, args...))
}

// addProvider adds the models of a provider and what its earlier connections
// left behind. The latter remain even while the provider itself is disabled.
func (b *builder) addProvider(providerName string, cfg config.ProviderConfig) error {
	var files modality.FilesAdapter
	switch _, supported := b.connectors[providerName]; {
	case !supported:
		b.warn("provider %s is configured but not supported by this runtime build", providerName)
	case !cfg.RuntimeEnabled(providerName):
		b.incomplete = append(b.incomplete, providerName)
	default:
		link, err := b.connect(providerName, cfg)
		if err != nil {
			return err
		}
		for modelName := range inOrder(cfg.Models) {
			if err := b.serve(b.registry, link, modelName); err != nil {
				b.warn("model %s/%s is disabled because %v", providerName, modelName, err)
			}
		}
		b.registry.active[providerName] = link.deploymentID
		files = link.files
	}

	account := b.registry.fileHandles.open(providerName, cfg, files)
	for _, authority := range cfg.CleanupAuthorities {
		if err := b.addCleanupAuthority(account, providerName, authority); err != nil {
			return fmt.Errorf("cleanup authority %s: %w", authority.DeploymentID, err)
		}
	}
	for _, authority := range cfg.RuntimeAuthorities {
		if err := b.addRuntimeAuthority(providerName, authority); err != nil {
			return fmt.Errorf("runtime authority %s: %w", authority.DeploymentID, err)
		}
	}
	return nil
}

func (b *builder) connect(providerName string, cfg config.ProviderConfig) (*connection, error) {
	connect, supported := b.connectors[providerName]
	if !supported {
		return nil, errors.New("the provider is not supported by this runtime build")
	}
	link := &connection{provider: providerName, config: cfg, media: b.media}
	if err := connect(link); err != nil {
		return nil, err
	}
	link.deploymentID = cmp.Or(link.deploymentID, strings.TrimSpace(cfg.DeploymentID), EvaluationConnectionDeploymentID)
	return link, nil
}

// serve adds a model that link reaches to a registry. The error says why the
// model cannot be served.
func (b *builder) serve(registry *Registry, link *connection, modelName string) error {
	settings := link.config.Models[modelName]
	model := newModel(b.catalog, link.provider, modelName, settings)
	model.ConnectionDeploymentID = link.deploymentID
	model.PricingTier = link.config.PricingTier
	model.PricingDeployment = link.config.PricingDeployment
	served, err := link.adapt(model.ID, settings)
	if err != nil {
		return err
	}
	if served == (adapters{}) {
		return fmt.Errorf("the provider has no API for modality %s", settings.Modality)
	}
	registry.add(model, served)
	return nil
}

func (b *builder) addCleanupAuthority(account *fileAccount, providerName string, authority config.ProviderCleanupAuthorityConfig) error {
	cfg := config.ProviderConfig{ProviderConnection: authority}
	link, err := b.connect(providerName, cfg)
	if err != nil {
		return err
	}
	if link.files == nil {
		return fmt.Errorf("%w: the connection does not store files", ErrAdapterMissing)
	}
	b.registry.fileHandles.retire(account, providerName, cfg, link.files)
	return nil
}

func (r *Registry) add(model *Model, served adapters) {
	r.models[model.ID] = model
	r.adapters[model.ID] = served
}

// SameConnections reports whether two registries reach their providers in the
// same way. They may not although the configuration is the same, because the
// credentials in a file can be replaced. Retained connections count until they
// expire.
func (r *Registry) SameConnections(other *Registry) bool {
	now := time.Now()
	retained := func(r *Registry) map[connectionKey]bool {
		keys := make(map[connectionKey]bool, len(r.retained))
		for key, connection := range r.retained {
			if now.Before(connection.until) {
				keys[key] = true
			}
		}
		return keys
	}
	return maps.Equal(r.active, other.active) && maps.Equal(retained(r), retained(other))
}

// ProviderCount returns the number of providers that serve at least one model.
func (r *Registry) ProviderCount() int {
	providers := map[string]bool{}
	for _, model := range r.models {
		providers[model.Provider] = true
	}
	return len(providers)
}

// The following methods return the adapter that serves a model, given its
// canonical ID.

func (r *Registry) GetChatAdapter(modelID string) (modality.ChatAdapter, error) {
	return adapterFor(modelID, r.adapters[modelID].chat)
}

func (r *Registry) GetEmbedAdapter(modelID string) (modality.EmbedAdapter, error) {
	return adapterFor(modelID, r.adapters[modelID].embed)
}

func (r *Registry) GetImageAdapter(modelID string) (modality.ImageAdapter, error) {
	return adapterFor(modelID, r.adapters[modelID].image)
}

func (r *Registry) GetVideoAdapter(modelID string) (modality.VideoAdapter, error) {
	return adapterFor(modelID, r.adapters[modelID].video)
}

func (r *Registry) GetVoiceAdapter(modelID string) (modality.VoiceAdapter, error) {
	return adapterFor(modelID, r.adapters[modelID].voice)
}

func (r *Registry) GetStreamingTranscriptionAdapter(modelID string) (modality.StreamingTranscriptionAdapter, error) {
	return adapterFor(modelID, r.adapters[modelID].transcription)
}

func (r *Registry) GetAudioAdapter(modelID string) (modality.AudioAdapter, error) {
	return adapterFor(modelID, r.adapters[modelID].audio)
}

func adapterFor[T comparable](owner string, adapter T) (T, error) {
	var missing T
	if adapter == missing {
		return missing, fmt.Errorf("%w: %s", ErrAdapterMissing, owner)
	}
	return adapter, nil
}

// inOrder iterates over a map in the order of its keys.
func inOrder[V any](values map[string]V) iter.Seq2[string, V] {
	return func(yield func(string, V) bool) {
		for _, key := range slices.Sorted(maps.Keys(values)) {
			if !yield(key, values[key]) {
				return
			}
		}
	}
}
