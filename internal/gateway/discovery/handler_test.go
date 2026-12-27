package discovery

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
)

const prices = `
version: 1
models:
  openai/gpt-test:
    source: https://example.com/prices
    effective_from: "2026-07-01"
    effective_until: "2027-07-01"
    notes: list price
    tiered_pricing:
      - {id: short, range: [0, 1000], input_per_mtok: 1, output_per_mtok: 0}
      - {range: [1000, 0], input_per_mtok: 2, output_per_mtok: 0}
    tiers:
      batch: {multiplier: 0.5}
    deployments:
      eu: {multiplier: 1.1}
    additional_units: {web_search: 0.01}
  replicate/film:
    source: https://example.com/prices
    effective_from: "2026-07-01"
    pricing: {output_per_video_second: 0.1}
    resolutions:
      4k: {output_per_video_second: 0.4}
    billing_mode: quota
    quota_bucket: films
    daily_limit: 5
    concurrency_limit: 2
`

// newGateway serves the lists for two models with prices and one without.
func newGateway(t *testing.T) http.Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{"openai": {
		APIKey: "key",
		Models: map[string]config.ModelConfig{
			"gpt-test": {Modality: modality.ModalityChat, MaxOutputTokens: 100},
			"embedder": {Modality: modality.ModalityEmbed, Dimensions: 8},
		},
	}, "replicate": {
		APIKey: "key",
		Models: map[string]config.ModelConfig{"film": {Modality: modality.ModalityVideo}},
	}}
	cfg.Routing.Aliases = map[string]string{"default-chat": "openai/gpt-test"}
	registry, _, err := provider.New(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "prices.yaml")
	if err := os.WriteFile(path, []byte(prices), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := pricing.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	h := New(gwruntime.NewHolderWithPricing(&cfg, registry, catalog))
	engine := gin.New()
	engine.GET("/v1/models", httputil.Handle(h.Models))
	engine.GET("/v1/model-capabilities", httputil.Handle(h.Capabilities))
	return contracttest.Handler(t, engine)
}

type list struct {
	Object string
	Data   []struct {
		ID         string
		ResolvesTo string `json:"resolves_to"`
		Billing    json.RawMessage
		Quota      json.RawMessage
	}
	Routing struct {
		Aliases []struct{ Alias, Target string }
	}
}

func get(t *testing.T, engine http.Handler, path string) list {
	t.Helper()
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
	var found list
	if err := json.Unmarshal(response.Body.Bytes(), &found); err != nil || response.Code != 200 {
		t.Fatalf("GET %s = %d %s", path, response.Code, response.Body)
	}
	return found
}

func sameJSON(t *testing.T, name string, got json.RawMessage, want string) {
	t.Helper()
	compact := func(text string) string {
		var value any
		if text == "" {
			return ""
		}
		if err := json.Unmarshal([]byte(text), &value); err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.MarshalIndent(value, "", "  ")
		return string(encoded)
	}
	if left, right := compact(string(got)), compact(want); left != right {
		t.Errorf("%s =\n%s\nwant\n%s", name, left, right)
	}
}

func TestModelLists(t *testing.T) {
	engine := newGateway(t)
	models := get(t, engine, "/v1/models")
	if models.Object != "list" || len(models.Data) != 3 || len(models.Routing.Aliases) != 1 || models.Routing.Aliases[0].Target != "openai/gpt-test" {
		t.Fatalf("models = %+v", models)
	}
	capabilities := get(t, engine, "/v1/model-capabilities?include_aliases=false")
	if capabilities.Object != "model_capabilities.list" || len(capabilities.Data) != 3 {
		t.Fatalf("capabilities = %+v", capabilities)
	}

	named := map[string]int{}
	withAliases := get(t, engine, "/v1/models?include_aliases=true")
	for index, model := range withAliases.Data {
		named[model.ID] = index
	}
	chat, alias := withAliases.Data[named["openai/gpt-test"]], withAliases.Data[named["default-chat"]]
	if len(withAliases.Data) != 4 || alias.ID != "default-chat" || alias.ResolvesTo != "openai/gpt-test" {
		t.Fatalf("models with aliases = %+v", withAliases.Data)
	}
	const chatPrices = `{"billing_mode":"usage_based","unit":"token","currency":"USD","source":"https://example.com/prices",
		"effective_from":"2026-07-01","effective_until":"2027-07-01","notes":"list price",
		"tiered_rates":[{"id":"short","range":[0,1000],"rates":{"input_per_mtok":1,"output_per_mtok":0}},{"range":[1000,0],"rates":{"input_per_mtok":2,"output_per_mtok":0}}],
		"tiers":{"batch":{"multiplier":0.5}},"deployments":{"eu":{"multiplier":1.1}},"additional_units":{"web_search":0.01}}`
	sameJSON(t, "the prices of a model", chat.Billing, chatPrices)
	sameJSON(t, "the prices of an alias", alias.Billing, chatPrices)
	sameJSON(t, "the quota of a model without one", chat.Quota, "")
	if unpriced := withAliases.Data[named["openai/embedder"]]; unpriced.ID == "" || unpriced.Billing != nil || unpriced.Quota != nil {
		t.Errorf("a model without prices = %+v", unpriced)
	}
}

func TestVideoPricesAndQuota(t *testing.T) {
	entry := pricing.Entry{
		Pricing: pricing.Rates{pricing.OutputPerVideoSecond: 0.1}, Resolutions: map[string]pricing.Rates{"4k": {pricing.OutputPerVideoSecond: 0.4}},
		BillingMode: "quota", QuotaBucket: "films", DailyLimit: new(float64), ConcurrencyLimit: new(int),
	}
	*entry.DailyLimit, *entry.ConcurrencyLimit = 5, 2
	billing, _ := json.Marshal(describePrices(entry))
	sameJSON(t, "prices", billing, `{"billing_mode":"quota","unit":"second","currency":"USD","rates":{"output_per_video_second":0.1},"resolutions":{"4k":{"output_per_video_second":0.4}}}`)
	quota, _ := json.Marshal(describeQuota(entry))
	sameJSON(t, "quota", quota, `{"quota_bucket":"films","unit":"second","daily_limit":5,"concurrency_limit":2}`)

	for name, entry := range map[string]pricing.Entry{
		"a bucket": {QuotaBucket: "films"}, "a daily limit": {DailyLimit: new(5.0)}, "a limit of concurrency": {ConcurrencyLimit: new(2)},
	} {
		if describeQuota(entry) == nil {
			t.Errorf("%s is not a quota", name)
		}
	}
}

func TestListsRefused(t *testing.T) {
	engine := newGateway(t)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest("GET", "/v1/models?include_aliases=yes", nil))
	if response.Code != 400 {
		t.Errorf("answer = %d %s", response.Code, response.Body)
	}
	unconfigured := gin.New()
	unconfigured.GET("/v1/models", httputil.Handle(New(&gwruntime.Holder{}).Models))
	response = httptest.NewRecorder()
	unconfigured.ServeHTTP(response, httptest.NewRequest("GET", "/v1/models", nil))
	if response.Code != 503 {
		t.Errorf("a gateway without configuration answers %d %s", response.Code, response.Body)
	}
}
