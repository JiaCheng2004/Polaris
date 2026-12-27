package responsecache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	cachepkg "github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/gin-gonic/gin"
)

var small = provider.Model{ID: "openai/text-embedding-3-small", Provider: "openai", Modality: modality.ModalityEmbed}

func enabled(adapt func(*config.Config)) *config.Config {
	cfg := config.Default()
	cfg.Cache.ResponseCache = config.ResponseCache{Enabled: true, TTL: time.Minute, MaxEntriesPerModel: 2}
	if adapt != nil {
		adapt(&cfg)
	}
	return &cfg
}

func newCache(t *testing.T, cfg *config.Config) (*Cache, *cachepkg.Memory) {
	t.Helper()
	backend := cachepkg.NewMemory()
	t.Cleanup(func() { _ = backend.Close() })
	return New(gwruntime.NewHolder(cfg, nil), backend), backend
}

func request(auth middleware.AuthContext) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil)
	middleware.SetAuthContext(c, auth)
	return c, response
}

func TestServeRepeatsAStoredResponse(t *testing.T) {
	cache, _ := newCache(t, enabled(nil))
	project := middleware.AuthContext{ProjectID: "project"}
	body := json.RawMessage(`{"model":"openai/text-embedding-3-small","data":[]}`)

	c, response := request(project)
	entry := cache.Entry(c, "embeddings", small, map[string]string{"input": "hello"})
	if entry.Serve(c) {
		t.Fatal("an empty cache answered")
	}
	if got := response.Header().Get(Header); got != "miss" {
		t.Errorf("%s = %q, want miss", Header, got)
	}
	entry.Store(c, modality.Usage{PromptTokens: 3, TotalTokens: 3}, body)

	c, response = request(project)
	if !cache.Entry(c, "embeddings", small, map[string]string{"input": "hello"}).Serve(c) {
		t.Fatal("the stored response was not served")
	}
	if response.Code != http.StatusOK || response.Body.String() != string(body) {
		t.Errorf("response = %d %s", response.Code, response.Body)
	}
	if response.Header().Get(Header) != "hit" || response.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Errorf("header = %v", response.Header())
	}
	outcome, _ := middleware.GetRequestOutcome(c)
	if outcome.Model != small.ID || outcome.Provider != "openai" || outcome.Modality != modality.ModalityEmbed || outcome.StatusCode != http.StatusOK ||
		outcome.CacheStatus != "hit" || outcome.PromptTokens != 3 || outcome.TokenSource != modality.TokenCountSourceProviderReported || outcome.UsageComplete {
		t.Errorf("outcome = %+v", outcome)
	}

	for name, other := range map[string]*Entry{
		"another input":     cache.Entry(c, "embeddings", small, map[string]string{"input": "bye"}),
		"another operation": cache.Entry(c, "moderations", small, map[string]string{"input": "hello"}),
		"another model":     cache.Entry(c, "embeddings", provider.Model{ID: "openai/text-embedding-3-large"}, map[string]string{"input": "hello"}),
	} {
		if other.Serve(c) {
			t.Errorf("%s got the stored response", name)
		}
	}
}

func TestEntryIsAbsentWithoutACache(t *testing.T) {
	disabled, _ := newCache(t, enabled(func(cfg *config.Config) { cfg.Cache.ResponseCache.Enabled = false }))
	broken, _ := newCache(t, enabled(func(cfg *config.Config) {
		cfg.Routing.Policies = []config.RoutePolicy{{Weights: config.RouteWeights{Cost: math.NaN()}}}
	}))
	working, _ := newCache(t, enabled(nil))
	for name, test := range map[string]struct {
		cache   *Cache
		request any
	}{
		"no backend":                         {New(gwruntime.NewHolder(enabled(nil), nil), nil), "a"},
		"no runtime":                         {New(nil, cachepkg.NewMemory()), "a"},
		"turned off":                         {disabled, "a"},
		"configuration that cannot be a key": {broken, "a"},
		"request that cannot be a key":       {working, make(chan int)},
	} {
		t.Run(name, func(t *testing.T) {
			c, response := request(middleware.AuthContext{})
			entry := test.cache.Entry(c, "embeddings", small, test.request)
			if entry != nil {
				t.Fatalf("Entry() = %+v", entry)
			}
			entry.Store(c, modality.Usage{}, json.RawMessage(`{}`))
			if entry.Serve(c) || response.Header().Get(Header) != "bypass" {
				t.Errorf("%s = %q, want bypass", Header, response.Header().Get(Header))
			}
		})
	}
}

// failing is a cache whose server cannot be reached.
type failing struct{ cachepkg.Cache }

func (failing) Get(context.Context, string) (string, bool, error) {
	return "", false, errors.New("connection refused")
}

func (failing) SetBounded(context.Context, string, string, string, time.Duration, int) error {
	return errors.New("connection refused")
}

func TestServeTreatsAFaultyCacheAsEmpty(t *testing.T) {
	c, response := request(middleware.AuthContext{})
	entry := New(gwruntime.NewHolder(enabled(nil), nil), failing{}).Entry(c, "embeddings", small, "a")
	entry.Store(c, modality.Usage{}, json.RawMessage(`{}`))
	if entry.Serve(c) || response.Header().Get(Header) != "miss" {
		t.Errorf("%s = %q, want miss", Header, response.Header().Get(Header))
	}

	cache, backend := newCache(t, enabled(nil))
	c, response = request(middleware.AuthContext{})
	entry = cache.Entry(c, "embeddings", small, "a")
	if err := backend.Set(context.Background(), entry.key, `{"body":`, time.Minute); err != nil {
		t.Fatal(err)
	}
	if entry.Serve(c) || response.Header().Get(Header) != "miss" {
		t.Errorf("a damaged entry was served as %q", response.Body)
	}
}

func TestStoreIsBounded(t *testing.T) {
	cache, _ := newCache(t, enabled(nil))
	c, _ := request(middleware.AuthContext{ProjectID: "project"})
	large := provider.Model{ID: "openai/text-embedding-3-large"}
	store := func(model provider.Model, input string) {
		cache.Entry(c, "embeddings", model, input).Store(c, modality.Usage{}, json.RawMessage(`{}`))
	}
	store(large, "a")
	store(small, "a")
	store(small, "b")
	store(small, "c")
	for _, test := range []struct {
		model provider.Model
		input string
		want  bool
	}{{small, "a", false}, {small, "b", true}, {small, "c", true}, {large, "a", true}} {
		if got := cache.Entry(c, "embeddings", test.model, test.input).Serve(c); got != test.want {
			t.Errorf("%s %q stored = %t, want %t", test.model.ID, test.input, got, test.want)
		}
	}

	for size, want := range map[int]bool{maxBodyBytes: true, maxBodyBytes + 1: false} {
		entry := cache.Entry(c, "embeddings", large, size)
		entry.Store(c, modality.Usage{}, json.RawMessage(`"`+strings.Repeat("a", size-2)+`"`))
		if got := entry.Serve(c); got != want {
			t.Errorf("a response of %d bytes stored = %t, want %t", size, got, want)
		}
	}
}

func TestReloadedConfigurationStartsAnew(t *testing.T) {
	first := enabled(nil)
	holder, backend := gwruntime.NewHolder(first, nil), cachepkg.NewMemory()
	defer func() { _ = backend.Close() }()
	cache := New(holder, backend)
	served := func() bool {
		c, _ := request(middleware.AuthContext{ProjectID: "project"})
		return cache.Entry(c, "embeddings", small, "a").Serve(c)
	}
	c, _ := request(middleware.AuthContext{ProjectID: "project"})
	cache.Entry(c, "embeddings", small, "a").Store(c, modality.Usage{}, json.RawMessage(`{}`))
	if !served() {
		t.Fatal("the response was not stored")
	}
	holder.Swap(enabled(func(cfg *config.Config) { cfg.Routing.Aliases = map[string]string{"a": "openai/b"} }), nil)
	if served() {
		t.Error("the response outlived the routes that it was produced under")
	}
	holder.Swap(enabled(nil), nil)
	if !served() {
		t.Error("the response is gone although everything is as it was")
	}
}

func namespace(t *testing.T, auth middleware.AuthContext, cfg *config.Config) string {
	t.Helper()
	cache, _ := newCache(t, cfg)
	c, _ := request(auth)
	value, err := cache.Namespace(c, &gwruntime.Snapshot{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestNamespaceSeparatesWhatMayDiffer(t *testing.T) {
	openAI := func(adapt func(*config.ProviderConfig)) *config.Config {
		return enabled(func(cfg *config.Config) {
			connection := config.ProviderConfig{APIKey: "key", BaseURL: "https://api.openai.com/v1", DeploymentID: "account-a-v1"}
			if adapt != nil {
				adapt(&connection)
			}
			cfg.Providers = map[string]config.ProviderConfig{"openai": connection}
		})
	}
	project := middleware.AuthContext{ProjectID: "project", KeyID: "key-a", AllowedModels: []string{"a", "b"}}
	seen := map[string]string{namespace(t, project, openAI(nil)): "reference", namespace(t, project, enabled(nil)): "no provider"}
	for name, test := range map[string]struct {
		auth   middleware.AuthContext
		config *config.Config
	}{
		"another project":           {middleware.AuthContext{ProjectID: "other", KeyID: "key-a", AllowedModels: []string{"a", "b"}}, openAI(nil)},
		"no project":                {middleware.AuthContext{KeyID: "key-a", AllowedModels: []string{"a", "b"}}, openAI(nil)},
		"no project, another key":   {middleware.AuthContext{KeyID: "key-b", AllowedModels: []string{"a", "b"}}, openAI(nil)},
		"key named like a project":  {middleware.AuthContext{KeyID: "project", AllowedModels: []string{"a", "b"}}, openAI(nil)},
		"no identity":               {middleware.AuthContext{AllowedModels: []string{"a", "b"}}, openAI(nil)},
		"other models allowed":      {middleware.AuthContext{ProjectID: "project", AllowedModels: []string{"a"}}, openAI(nil)},
		"models limited by policy":  {middleware.AuthContext{ProjectID: "project", PolicyModels: []string{"a", "b"}}, openAI(nil)},
		"other modalities allowed":  {middleware.AuthContext{ProjectID: "project", AllowedModels: []string{"a", "b"}, AllowedModalities: []modality.Modality{modality.ModalityEmbed}}, openAI(nil)},
		"modalities limited":        {middleware.AuthContext{ProjectID: "project", AllowedModels: []string{"a", "b"}, PolicyModalities: []modality.Modality{modality.ModalityEmbed}}, openAI(nil)},
		"other actions allowed":     {middleware.AuthContext{ProjectID: "project", AllowedModels: []string{"a", "b"}, Actions: []identity.Action{identity.ActionEmbed}}, openAI(nil)},
		"another provider account":  {project, openAI(func(p *config.ProviderConfig) { p.DeploymentID = "account-a-v2" })},
		"another provider endpoint": {project, openAI(func(p *config.ProviderConfig) { p.BaseURL = "https://eu.api.openai.com/v1" })},
		"another provider timeout":  {project, openAI(func(p *config.ProviderConfig) { p.Timeout = time.Minute })},
		"another model declaration": {project, openAI(func(p *config.ProviderConfig) { p.Models = map[string]config.ModelConfig{"a": {Dimensions: 3}} })},
		"another environment":       {project, enabled(func(cfg *config.Config) { cfg.Deployment.Environment = "staging" })},
		"another route":             {project, enabled(func(cfg *config.Config) { cfg.Routing.Aliases = map[string]string{"a": "openai/b"} })},
		"another output policy": {project, enabled(func(cfg *config.Config) {
			cfg.Guardrails = config.GuardrailsConfig{Enabled: true, Policies: []config.GuardrailPolicyConfig{{Name: "redact", Action: "redact", Phase: "response"}}}
		})},
	} {
		value := namespace(t, test.auth, test.config)
		if other, taken := seen[value]; taken {
			t.Errorf("%s shares its namespace with %s", name, other)
		}
		seen[value] = name
		if strings.Contains(value, "account-a") {
			t.Errorf("namespace %q shows the deployment ID", value)
		}
	}

	reordered := middleware.AuthContext{ProjectID: "project", KeyID: "key-b", AllowedModels: []string{"b", "a"}}
	if namespace(t, reordered, openAI(nil)) != namespace(t, project, openAI(nil)) {
		t.Error("keys of one project with the same permissions do not share responses")
	}
}

func TestNamespaceIsIndependentOfSecrets(t *testing.T) {
	withSecret := func(secret string) *config.Config {
		return enabled(func(cfg *config.Config) {
			cfg.Providers = map[string]config.ProviderConfig{"provider": {
				APIKey: secret, AccessKeyID: secret, AccessKeySecret: secret, SessionToken: secret, AppID: secret,
				SpeechAPIKey: secret, SpeechAccessToken: secret, CredentialsFile: secret,
				BaseURL: fmt.Sprintf("https://user:%s@api.example.com/v1?token=%s#%s", secret, secret, secret),
				Models: map[string]config.ModelConfig{"audio": {RealtimeSession: config.AudioRealtimeConfig{
					URL: "https://audio.example.com/session?token=" + secret, AppKey: secret,
				}}},
			}}
			cfg.Guardrails.Policies = []config.GuardrailPolicyConfig{{Detectors: map[string]config.GuardrailDetectorConfig{
				"webhook": {URL: "https://guard.example.com/check?token=" + secret},
			}}}
		})
	}
	first := withSecret("first")
	if namespace(t, middleware.AuthContext{}, first) != namespace(t, middleware.AuthContext{}, withSecret("second")) {
		t.Error("the namespace depends on a credential")
	}
	provider := first.Providers["provider"]
	if provider.Models["audio"].RealtimeSession.AppKey != "first" || !strings.Contains(first.Guardrails.Policies[0].Detectors["webhook"].URL, "first") {
		t.Error("computing the namespace changed the configuration")
	}
}

func BenchmarkEntry(b *testing.B) {
	cfg := enabled(func(cfg *config.Config) {
		cfg.Providers = map[string]config.ProviderConfig{}
		for i := range 17 {
			models := map[string]config.ModelConfig{}
			for j := range 6 {
				models[fmt.Sprint("model-", j)] = config.ModelConfig{Modality: modality.ModalityChat, Capabilities: []modality.Capability{modality.CapabilityStreaming}}
			}
			cfg.Providers[fmt.Sprint("provider-", i)] = config.ProviderConfig{BaseURL: "https://api.example.com/v1", Models: models}
		}
	})
	cache := New(gwruntime.NewHolder(cfg, nil), cachepkg.NewMemory())
	c, _ := request(middleware.AuthContext{ProjectID: "project"})
	b.ReportAllocs()
	for b.Loop() {
		cache.Entry(c, "embeddings", small, "hello")
	}
}
