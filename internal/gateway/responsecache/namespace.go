package responsecache

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
)

// Namespace returns what every cache key has to contain, so that a response never
// reaches another project and never outlives the permissions, policies, routes or
// provider settings that it was produced under.
func (r *Cache) Namespace(c *gin.Context, snapshot *gwruntime.Snapshot) (string, error) {
	configuration, err := r.configDigest(snapshot.Config)
	if err != nil {
		return "", err
	}
	auth := middleware.GetAuthContext(c)
	tenant := "project:" + auth.ProjectID
	if auth.ProjectID == "" {
		tenant = "key:" + cmp.Or(auth.KeyID, auth.OwnerID, auth.TokenSource)
	}
	document, err := json.Marshal([]any{
		tenant,
		slices.Sorted(slices.Values(auth.Actions)),
		slices.Sorted(slices.Values(auth.AllowedModels)),
		slices.Sorted(slices.Values(auth.AllowedModalities)),
		slices.Sorted(slices.Values(auth.PolicyModels)),
		slices.Sorted(slices.Values(auth.PolicyModalities)),
		configuration,
	})
	if err != nil {
		return "", err
	}
	return digest(document), nil
}

type configDigest struct {
	config *config.Config
	sum    string
}

// configDigest remembers the result for the current configuration, which is
// replaced and not modified when it changes.
func (r *Cache) configDigest(cfg *config.Config) (string, error) {
	if known := r.digest.Load(); known != nil && known.config == cfg {
		return known.sum, nil
	}
	sum, err := digestConfig(cfg)
	if err != nil {
		return "", err
	}
	r.digest.Store(&configDigest{config: cfg, sum: sum})
	return sum, nil
}

// digestConfig covers the settings that can affect an output. Credentials are
// left out: an unkeyed digest of them, visible in cache keys, could be used to
// test guesses. Operators change deployment_id when they switch accounts.
func digestConfig(cfg *config.Config) (string, error) {
	providers := make(map[string]any, len(cfg.Providers))
	for name, provider := range cfg.Providers {
		models := maps.Clone(provider.Models)
		for id, model := range models {
			model.RealtimeSession.AppKey = ""
			model.RealtimeSession.URL = withoutSecrets(model.RealtimeSession.URL)
			models[id] = model
		}
		providers[name] = []any{
			provider.DeploymentID, provider.ProjectName, provider.ProjectID, provider.Location,
			withoutSecrets(provider.BaseURL), provider.Timeout, provider.Retry, models,
		}
	}
	guardrails := cfg.Guardrails
	guardrails.Policies = slices.Clone(guardrails.Policies)
	for i := range guardrails.Policies {
		detectors := maps.Clone(guardrails.Policies[i].Detectors)
		for name, detector := range detectors {
			detector.URL = withoutSecrets(detector.URL)
			detectors[name] = detector
		}
		guardrails.Policies[i].Detectors = detectors
	}
	document, err := json.Marshal([]any{cfg.Deployment.Environment, providers, cfg.Routing, guardrails})
	if err != nil {
		return "", err
	}
	return digest(document), nil
}

// withoutSecrets removes the parts of a URL that can carry credentials.
func withoutSecrets(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: parsed.Path}).String()
}
