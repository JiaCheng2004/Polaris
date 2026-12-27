package operations

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/gateway/drain"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/gin-gonic/gin"
)

type dependency func(context.Context) error

func (d dependency) Ping(ctx context.Context) error { return d(ctx) }

func works(context.Context) error { return nil }
func fails(context.Context) error {
	return errors.New("dial postgres://user:secret@db.internal/polaris")
}
func hangs(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// gateway returns the dependencies of a gateway with one model that is ready.
func gateway(t *testing.T, adapt func(*config.Config)) Deps {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{"openai": {
		APIKey: "key",
		Models: map[string]config.ModelConfig{"gpt-test": {Modality: modality.ModalityChat, MaxOutputTokens: 100}},
	}}
	cfg.Observability.Metrics.Enabled = true
	if adapt != nil {
		adapt(&cfg)
	}
	registry, _, err := provider.New(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	return Deps{
		Runtime: gwruntime.NewHolder(&cfg, registry), Store: dependency(works), Cache: dependency(works),
		Drainer: drain.NewRegistry(), Reliability: reliability.NewManager(gwruntime.ReliabilityConfig(&cfg), nil), Metrics: metrics.NewRecorder(),
	}
}

func get(t *testing.T, path string, handler httputil.Handler) *httptest.ResponseRecorder {
	t.Helper()
	engine, response := gin.New(), httptest.NewRecorder()
	engine.GET(path, httputil.Handle(handler))
	contracttest.Handler(t, engine).ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	return response
}

func TestLiveness(t *testing.T) {
	// A process whose dependencies are down is still alive.
	if response := get(t, "/health", New(Deps{}).Live); response.Code != 200 || response.Body.String() != `{"status":"ok"}` {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
}

func TestReadiness(t *testing.T) {
	closed := func(cfg *config.Config) { cfg.Cache.RateLimit.FailMode = "closed" }
	for name, test := range map[string]struct {
		configure func(*config.Config)
		adapt     func(*Deps)
		status    int
		want      string
	}{
		"everything works": {nil, nil, 200, `{"status":"ready","store":"ok","cache":"ok","providers":1,"operations":{"status":"ok","required":1,"eligible":1}}`},
		"the database is down": {nil, func(deps *Deps) { deps.Store = dependency(fails) }, 503,
			`{"status":"not_ready","store":"unavailable","cache":"ok","providers":1,"operations":{"status":"ok","required":1,"eligible":1}}`},
		"the rate limiter counts without the cache": {nil, func(deps *Deps) { deps.Cache = dependency(fails) }, 200,
			`{"status":"ready","store":"ok","cache":"unavailable","providers":1,"operations":{"status":"ok","required":1,"eligible":1}}`},
		"the rate limiter needs the cache": {closed, func(deps *Deps) { deps.Cache = dependency(fails) }, 503,
			`{"status":"not_ready","store":"ok","cache":"unavailable","providers":1,"operations":{"status":"ok","required":1,"eligible":1}}`},
		"the database is down, the rate limiter works": {closed, func(deps *Deps) { deps.Store = dependency(fails) }, 503,
			`{"status":"not_ready","store":"unavailable","cache":"ok","providers":1,"operations":{"status":"ok","required":1,"eligible":1}}`},
		"the manifests admit nothing": {
			func(cfg *config.Config) {
				cfg.Manifests = config.ProviderManifestConfig{Enabled: true, Directory: "../../../config/provider-manifests"}
			}, nil, 503,
			`{"status":"not_ready","store":"ok","cache":"ok","providers":1,"operations":{"status":"incomplete","required":1,"eligible":0}}`},
		"there is no rate limiter": {
			func(cfg *config.Config) { closed(cfg); cfg.Cache.RateLimit.Enabled = false },
			func(deps *Deps) { deps.Cache = dependency(fails) }, 200,
			`{"status":"ready","store":"ok","cache":"unavailable","providers":1,"operations":{"status":"ok","required":1,"eligible":1}}`},
		"no provider is configured": {func(cfg *config.Config) { cfg.Providers = nil }, nil, 503,
			`{"status":"not_ready","store":"ok","cache":"ok","providers":0,"operations":{"status":"incomplete","required":0,"eligible":0}}`},
		"nothing is configured": {nil, func(deps *Deps) { *deps = Deps{} }, 503,
			`{"status":"not_ready","store":"unavailable","cache":"unavailable","providers":0,"operations":{"status":"incomplete","required":0,"eligible":0}}`},
		"the process shuts down": {nil, func(deps *Deps) { deps.Drainer.SetDraining() }, 503, `{"status":"draining"}`},
	} {
		t.Run(name, func(t *testing.T) {
			deps := gateway(t, test.configure)
			if test.adapt != nil {
				test.adapt(&deps)
			}
			if response := get(t, "/ready", New(deps).Ready); response.Code != test.status || response.Body.String() != test.want {
				t.Errorf("answer = %d %s\nwant %d %s", response.Code, response.Body, test.status, test.want)
			}
		})
	}
}

func TestReadinessDoesNotWaitLong(t *testing.T) {
	deps := gateway(t, nil)
	deps.Store, deps.Cache = dependency(hangs), dependency(hangs)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if response := get(t, "/ready", New(deps).Ready); response.Code != 503 {
			t.Errorf("answer = %d %s", response.Code, response.Body)
		}
		if waited := time.Since(start); waited != checkTimeout {
			t.Errorf("the answer took %v", waited)
		}
	})
}

func TestReadinessShowsWhatRequestsHaveSeen(t *testing.T) {
	deps := gateway(t, nil)
	if _, err := deps.Reliability.Admit("openai", "openai/gpt-test"); err != nil {
		t.Fatal(err)
	}
	response := get(t, "/ready", New(deps).Ready)
	var report struct {
		Reliability []struct {
			Provider, Model, Breaker string
			Inflight                 int
		}
	}
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil || response.Code != 200 || len(report.Reliability) != 2 {
		t.Fatalf("answer = %d %s", response.Code, response.Body)
	}
	connection, model := report.Reliability[0], report.Reliability[1]
	if connection.Provider != "openai" || connection.Model != "" || model.Model != "openai/gpt-test" || model.Breaker != "closed" || model.Inflight != 1 {
		t.Errorf("reliability = %+v", report.Reliability)
	}
}

func TestMetrics(t *testing.T) {
	deps := gateway(t, nil)
	if response := get(t, "/metrics", New(deps).Metrics); response.Code != 200 || !strings.Contains(response.Body.String(), "polaris_") {
		t.Errorf("answer = %d %.200s", response.Code, response.Body)
	}
	for name, deps := range map[string]Deps{
		"disabled":      gateway(t, func(cfg *config.Config) { cfg.Observability.Metrics.Enabled = false }),
		"no runtime":    {Metrics: metrics.NewRecorder()},
		"empty runtime": {Runtime: &gwruntime.Holder{}, Metrics: metrics.NewRecorder()},
	} {
		if response := get(t, "/metrics", New(deps).Metrics); response.Code != 404 || !strings.Contains(response.Body.String(), `"metrics_disabled"`) {
			t.Errorf("%s: answer = %d %.200s", name, response.Code, response.Body)
		}
	}
}
