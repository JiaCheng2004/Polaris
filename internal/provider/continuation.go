package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

type connectionKey struct {
	provider     string
	deploymentID string
}

// retainedConnection is a connection that the configuration has replaced, but
// that must still finish what was started on it.
type retainedConnection struct {
	registry *Registry
	until    time.Time
}

// addRuntimeAuthority retains an earlier connection of a provider. Its models
// get a registry of their own, so no new request can reach them.
func (b *builder) addRuntimeAuthority(providerName string, authority config.ProviderRuntimeAuthorityConfig) error {
	until, err := config.ParseProviderRuntimeAuthorityRetainUntil(authority.RetainUntil)
	if err != nil {
		return fmt.Errorf("invalid retain_until: %w", err)
	}
	cfg := config.ProviderConfig{ProviderConnection: authority.ProviderConnection, Models: authority.Models}
	if providerName == "google-vertex" && strings.TrimSpace(cfg.CredentialsFile) == "" {
		// Ambient credentials are those of the active connection.
		return errors.New("an explicit credential source is required")
	}
	if !cfg.RuntimeEnabled(providerName) {
		return errors.New("credentials are incomplete")
	}
	link, err := b.connect(providerName, cfg)
	if err != nil {
		return err
	}
	key := connectionKey{providerName, link.deploymentID}
	if _, exists := b.registry.retained[key]; exists {
		return errors.New("duplicate deployment id")
	}

	registry := &Registry{
		models:        map[string]*Model{},
		adapters:      map[string]adapters{},
		certification: b.registry.certification,
	}
	for modelName := range inOrder(cfg.Models) {
		if err := b.serve(registry, link, modelName); err != nil {
			return fmt.Errorf("model %s/%s cannot be continued because %w", providerName, modelName, err)
		}
	}
	for modelID, served := range registry.adapters {
		if served.video != nil {
			served.video = continuationVideoAdapter{served.video}
			registry.adapters[modelID] = served
		}
	}
	b.registry.retained[key] = retainedConnection{registry: registry, until: until}
	return nil
}

// Continuation returns the registry and the model that can continue what an
// earlier request started, such as a video job. Only the same model on the same
// connection qualifies: the active connection, or one that the configuration
// retains after a credential rotation.
func (r *Registry) Continuation(providerName, deploymentID, modelID string) (*Registry, Model, error) {
	registry := r
	if model, ok := r.models[modelID]; !ok || model.ConnectionDeploymentID != deploymentID {
		retained, ok := r.retained[connectionKey{providerName, deploymentID}]
		if !ok || !time.Now().Before(retained.until) {
			return nil, Model{}, fmt.Errorf("%w: %s/%s", ErrContinuationAuthorityUnavailable, providerName, deploymentID)
		}
		registry = retained.registry
	}
	model, ok := registry.models[modelID]
	if !ok || model.Provider != providerName {
		return nil, Model{}, fmt.Errorf("%w: %s does not serve %s", ErrContinuationAuthorityUnavailable, providerName, modelID)
	}
	return registry, *model, nil
}

// continuationVideoAdapter can follow and cancel jobs, but not start one.
type continuationVideoAdapter struct {
	modality.VideoAdapter
}

func (continuationVideoAdapter) Generate(context.Context, *modality.VideoRequest) (*modality.VideoJob, error) {
	return nil, fmt.Errorf("%w: a retained connection cannot start a video job", ErrContinuationAuthorityUnavailable)
}
