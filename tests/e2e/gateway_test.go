// Package e2e checks the gateway with real providers. That costs money, so these tests run only on
// request: `make live-smoke` asks every provider for a little of everything, and `make load-check`
// asks some of them for much at the same time. docs/PROVIDER_VALIDATION.md and
// docs/LOAD_TESTING.md explain the settings.
//
// The ordinary tests run the same checks with an imitation of OpenAI, so that they work when
// somebody needs them.
package e2e

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/provider/verification"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/JiaCheng2004/Polaris/internal/store/sqlite"
	"github.com/JiaCheng2004/Polaris/pkg/client"
	"github.com/gin-gonic/gin"
)

// liveGateway is a gateway and a client for it.
type liveGateway struct {
	*client.Client
	url        string
	aliases    []string
	configured *provider.Registry // all models of the configuration
	running    *provider.Registry // those whose provider has credentials
}

// root is the directory of the repository. Paths that somebody gives to `make`, and those
// inside a configuration, are relative to it.
var root, _ = filepath.Abs("../..")

// startGateway runs a gateway with an empty SQLite database and the cache in memory.
func startGateway(t *testing.T, change func(*config.Config)) *liveGateway {
	t.Helper()
	t.Chdir(root)
	gin.SetMode(gin.ReleaseMode)
	cfg, _, err := config.Load(cmp.Or(os.Getenv("POLARIS_LIVE_SMOKE_CONFIG"), "config/polaris.live-smoke.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Store.DSN = filepath.Join(t.TempDir(), "polaris.db")
	if change != nil {
		change(cfg)
	}
	configured, _, err := provider.Configured(cfg)
	if err != nil {
		t.Fatal(err)
	}
	running, _, err := provider.New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	database, err := sqlite.New(cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	requests := store.NewAsyncRequestLogger(database, logger, store.NewLoggerConfig(5000, 25*time.Millisecond))
	t.Cleanup(func() { _ = requests.Close(context.Background()) })
	engine, err := gateway.NewEngine(gateway.Dependencies{
		Config:        cfg,
		Logger:        logger,
		Persistence:   gateway.NewEvaluationPersistence(database),
		Cache:         cache.NewMemory(),
		Registry:      running,
		RequestLogger: requests,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	caller, err := client.New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &liveGateway{
		Client: caller, url: server.URL, aliases: slices.Sorted(maps.Keys(cfg.Routing.Aliases)), configured: configured, running: running,
	}
}

// suite is a kind of live test. The names of its settings begin with prefix.
type suite struct {
	prefix string
	strict bool // whether a provider without credentials is a failure
}

// require skips the test if one of the models is not wanted or not available.
func (s suite) require(t *testing.T, g *liveGateway, names ...string) {
	t.Helper()
	for _, name := range names {
		if reason, failure := s.obstacle(g, name); failure {
			t.Fatal(reason)
		} else if reason != "" {
			t.Skip(reason)
		}
	}
}

// obstacle says why a model cannot be tested, if there is a reason. The catalog knows which
// models are tested only on request; the lack of credentials is a failure for these.
func (s suite) obstacle(g *liveGateway, name string) (reason string, failure bool) {
	resolution, err := g.configured.Resolve(name, "", nil)
	if err != nil {
		return fmt.Sprintf("model %s: %v", name, err), true
	}
	model, requested := resolution.Model, false
	switch verification.ClassOf(model) {
	case verification.ClassSkipped:
		return "the catalog excludes " + model.ID + " from live tests", false
	case verification.ClassOptIn:
		variable := s.prefix + "PROVIDER_" + strings.ToUpper(strings.ReplaceAll(model.Provider, "-", "_"))
		requested = os.Getenv(s.prefix+"INCLUDE_OPT_IN") == "1" || os.Getenv(variable) == "1"
		if !requested {
			return model.ID + " is tested only with " + variable + "=1", false
		}
	}
	if _, err := g.running.Resolve(name, "", nil); err != nil {
		return "the credentials for " + model.ID + " are missing", s.strict || requested
	}
	return "", false
}
