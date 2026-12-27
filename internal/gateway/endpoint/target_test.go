package endpoint

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/manifest"
	"github.com/gin-gonic/gin"
)

func holder(t *testing.T, adapt func(*config.Config)) *gwruntime.Holder {
	t.Helper()
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{"openai": {APIKey: "key", Models: map[string]config.ModelConfig{
		"gpt-6.2-sol":            {Modality: modality.ModalityChat, Capabilities: []modality.Capability{modality.CapabilityStreaming}},
		"text-embedding-3-small": {Modality: modality.ModalityEmbed},
		"unpriced":               {Modality: modality.ModalityEmbed},
	}}}
	cfg.Routing.Aliases = map[string]string{"default-embed": "openai/text-embedding-3-small"}
	if adapt != nil {
		adapt(&cfg)
	}
	registry, _, err := provider.New(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	return gwruntime.NewHolder(&cfg, registry)
}

func request(auth middleware.AuthContext) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil)
	middleware.SetAuthContext(c, auth)
	return c
}

func embeddings(model string) Selection {
	return Selection{Endpoint: "embeddings", Model: model, Modality: modality.ModalityEmbed, Operation: manifest.OperationEmbeddingCreate}
}

func TestSelect(t *testing.T) {
	c := request(middleware.AuthContext{})
	adapter, model, err := Select(c, Deps{Runtime: holder(t, nil)}, embeddings("default-embed"), (*provider.Registry).GetEmbedAdapter)
	if err != nil || adapter == nil {
		t.Fatalf("Select() = %v, %v", adapter, err)
	}
	if model.ID != "openai/text-embedding-3-small" {
		t.Errorf("model = %q", model.ID)
	}
	for name, want := range map[string]string{
		"X-Polaris-Resolved-Model": model.ID, "X-Polaris-Resolved-Provider": "openai", "X-Polaris-Routing-Mode": "alias",
	} {
		if got := c.Writer.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestSelectRefusals(t *testing.T) {
	routed := func(routing modality.RoutingOptions) Selection {
		selection := embeddings("default-embed")
		selection.Routing = &routing
		return selection
	}
	streaming := embeddings("default-embed")
	streaming.Capabilities = []modality.Capability{modality.CapabilityStreaming}
	requirePrices := holder(t, func(cfg *config.Config) { cfg.Pricing.FailOnMissing = true })
	uncertified := holder(t, func(cfg *config.Config) {
		cfg.Manifests.Enabled, cfg.Manifests.Directory = true, "../../../config/provider-manifests"
	})

	for name, test := range map[string]struct {
		runtime   *gwruntime.Holder
		auth      middleware.AuthContext
		selection Selection
		status    int
		code      string
		param     string
	}{
		"no runtime":         {nil, middleware.AuthContext{}, embeddings("default-embed"), 503, "registry_unavailable", "model"},
		"unknown name":       {holder(t, nil), middleware.AuthContext{}, embeddings("nothing"), 404, "unknown_alias", "model"},
		"unknown model":      {holder(t, nil), middleware.AuthContext{}, embeddings("openai/nothing"), 404, "unknown_model", "model"},
		"other modality":     {holder(t, nil), middleware.AuthContext{}, embeddings("openai/gpt-6.2-sol"), 400, "modality_mismatch", "model"},
		"missing capability": {holder(t, nil), middleware.AuthContext{}, streaming, 400, "capability_missing", "model"},
		"model not allowed":  {holder(t, nil), middleware.AuthContext{AllowedModels: []string{"google/*"}}, embeddings("default-embed"), 403, "model_not_allowed", "model"},
		"kind not allowed":   {holder(t, nil), middleware.AuthContext{AllowedModalities: []modality.Modality{modality.ModalityChat}}, embeddings("default-embed"), 403, "modality_not_allowed", "model"},
		"no price":           {requirePrices, middleware.AuthContext{}, embeddings("openai/unpriced"), 400, "model_not_priced", "model"},
		"not certified":      {uncertified, middleware.AuthContext{}, embeddings("default-embed"), 503, "provider_operation_ineligible", "model"},
		"bad capability":     {holder(t, nil), middleware.AuthContext{}, routed(modality.RoutingOptions{Capabilities: []modality.Capability{"flying"}}), 400, "invalid_routing_capability", "routing.capabilities"},
		"bad status":         {holder(t, nil), middleware.AuthContext{}, routed(modality.RoutingOptions{Statuses: []string{"beta"}}), 400, "invalid_routing_status", "routing.statuses"},
		"bad class":          {holder(t, nil), middleware.AuthContext{}, routed(modality.RoutingOptions{VerificationClasses: []string{"lax"}}), 400, "invalid_routing_verification_class", "routing.verification_classes"},
		"bad cost tier":      {holder(t, nil), middleware.AuthContext{}, routed(modality.RoutingOptions{CostTier: "free"}), 400, "invalid_routing_cost_tier", "routing.cost_tier"},
		"bad latency tier":   {holder(t, nil), middleware.AuthContext{}, routed(modality.RoutingOptions{LatencyTier: "instant"}), 400, "invalid_routing_latency_tier", "routing.latency_tier"},
		"empty provider":     {holder(t, nil), middleware.AuthContext{}, routed(modality.RoutingOptions{Providers: []string{" "}}), 400, "invalid_routing_value", "routing"},
		"empty exclusion":    {holder(t, nil), middleware.AuthContext{}, routed(modality.RoutingOptions{ExcludeProviders: []string{""}}), 400, "invalid_routing_value", "routing"},
		"empty preference":   {holder(t, nil), middleware.AuthContext{}, routed(modality.RoutingOptions{Prefer: []string{""}}), 400, "invalid_routing_value", "routing"},
	} {
		t.Run(name, func(t *testing.T) {
			c := request(test.auth)
			_, _, err := Select(c, Deps{Runtime: test.runtime}, test.selection, (*provider.Registry).GetEmbedAdapter)
			assertError(t, err, test.status, test.code, test.param)
			if got := c.Writer.Header().Get("X-Polaris-Resolved-Model"); got != "" {
				t.Errorf("a refused request was told that %q would answer", got)
			}
		})
	}

	_, _, err := Select(request(middleware.AuthContext{}), Deps{Runtime: holder(t, nil)}, embeddings("default-embed"), (*provider.Registry).GetVideoAdapter)
	assertError(t, err, http.StatusBadGateway, "adapter_unavailable", "model")
}

func TestMaxOutputTokens(t *testing.T) {
	limited := provider.Model{MaxOutputTokens: 100}
	for _, test := range []struct {
		model     provider.Model
		requested int
		want      int
	}{{limited, 7, 7}, {limited, 0, 100}, {limited, -1, 100}, {provider.Model{}, 0, 1024}, {provider.Model{}, 7, 7}} {
		if got := MaxOutputTokens(test.model, test.requested, 1024); got != test.want {
			t.Errorf("MaxOutputTokens(%d, %d) = %d, want %d", test.model.MaxOutputTokens, test.requested, got, test.want)
		}
	}
}

func TestOffers(t *testing.T) {
	for _, test := range []struct {
		values []string
		value  string
		want   bool
	}{
		{nil, "anything", true},
		{[]string{"alloy", " Echo "}, "echo", true},
		{[]string{"alloy"}, "ALLOY ", true},
		{[]string{"alloy"}, "", false},
		{[]string{"alloy"}, "all", false},
	} {
		if got := Offers(test.values, test.value); got != test.want {
			t.Errorf("Offers(%q, %q) = %t", test.values, test.value, got)
		}
	}
}
