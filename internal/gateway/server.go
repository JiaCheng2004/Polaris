// Package gateway composes the HTTP server of Polaris: it connects the endpoints in the
// packages below it with the process and lays down the routes and their middleware.
//
//	server.go       what the process has to supply, and the listeners
//	persistence.go  which part of the database the routes can reach
//	routes.go       the routes
//	routes_mcp.go   the routes for MCP, which have an authentication of their own
package gateway

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/drain"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/gateway/operations"
	"github.com/JiaCheng2004/Polaris/internal/gateway/projects"
	"github.com/JiaCheng2004/Polaris/internal/gateway/realtime"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/gateway/video"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/JiaCheng2004/Polaris/internal/tooling"
	"github.com/gin-gonic/gin"
)

// authCacheTTL is how long the evaluation modes remember a key.
const authCacheTTL = time.Minute

// Dependencies is what the process supplies. Only Config and Persistence are always
// required; production also needs what validateProduction names.
type Dependencies struct {
	Config      *config.Config
	Persistence Persistence
	Durable     Durable
	Cache       cache.Cache
	// Registry is used only without Runtime.
	Registry        *provider.Registry
	Runtime         *gwruntime.Holder
	AuthCache       *middleware.APIKeyCache
	VirtualKeyCache *middleware.VirtualKeyCache
	ToolRegistry    *tooling.Registry
	Reliability     *reliability.Manager
	StreamDrainer   *drain.Registry
	Metrics         *metrics.Recorder
	Logger          *slog.Logger
	RequestLogger   *store.AsyncRequestLogger
	AuditLogger     *store.AsyncAuditLogger // nil if auditing is off
	Version         string                  // of Polaris
}

// Durable holds the PostgreSQL repositories of projects. The evaluation modes have none.
type Durable struct {
	Authenticator middleware.ProjectAuthenticator
	Directory     projects.Directory
	Budgets       interface {
		middleware.HardBudgetRepository
		projects.Budgets
		realtime.Budgets
	}
	Idempotency middleware.DurableIdempotencyRepository
	Jobs        video.Jobs
	Sessions    realtime.Sessions
}

// complete checks the dependencies and fills in those that were left out.
func (deps Dependencies) complete() (Dependencies, error) {
	if deps.Config == nil {
		return deps, errors.New("the configuration is required")
	}
	persistence, err := deps.Persistence.resolve(deps.Config)
	if err != nil {
		return deps, err
	}
	deps.Persistence = persistence
	if deps.Runtime == nil {
		deps.Runtime = gwruntime.NewHolder(deps.Config, deps.Registry)
	}
	if deps.AuthCache == nil {
		deps.AuthCache = middleware.NewAPIKeyCache(authCacheTTL)
	}
	if deps.VirtualKeyCache == nil {
		deps.VirtualKeyCache = middleware.NewVirtualKeyCache(authCacheTTL)
	}
	if deps.ToolRegistry == nil {
		deps.ToolRegistry = tooling.NewRegistry()
	}
	if deps.Metrics == nil {
		deps.Metrics = metrics.NewRecorder()
	}
	if deps.Reliability == nil {
		deps.Reliability = reliability.NewManager(gwruntime.ReliabilityConfig(deps.Config), deps.Metrics)
	}
	if deps.StreamDrainer == nil {
		deps.StreamDrainer = drain.NewRegistry()
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	return deps, nil
}

// validateProduction refuses a production gateway that would fail only later, request by
// request.
func (deps Dependencies) validateProduction() error {
	var missing []string
	for _, dependency := range []struct {
		name    string
		present bool
	}{
		{"provider registry", deps.Registry != nil},
		{"cache", deps.Cache != nil},
		{"project control plane", deps.Durable.Directory != nil},
		{"hard-budget repository", deps.Durable.Budgets != nil},
		{"durable idempotency repository", deps.Durable.Idempotency != nil},
		{"durable job repository", deps.Durable.Jobs != nil},
		{"durable session repository", deps.Durable.Sessions != nil},
		{"request logger", deps.RequestLogger != nil},
		{"audit logger", deps.AuditLogger != nil || !deps.Config.Observability.Audit.Enabled},
	} {
		if !dependency.present {
			missing = append(missing, dependency.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("production dependency graph is incomplete: %s", strings.Join(missing, ", "))
	}
	return nil
}

// NewEngine returns the handler of the public API.
func NewEngine(deps Dependencies) (*gin.Engine, error) {
	deps, err := deps.complete()
	if err != nil {
		return nil, err
	}
	if deps.Config.Auth.Mode == config.AuthModeProject {
		if deps.Durable.Authenticator == nil {
			return nil, errors.New("auth.mode=project needs the project authenticator")
		}
		if deps.Config.Deployment.Profile == config.DeploymentProduction {
			if err := deps.validateProduction(); err != nil {
				return nil, err
			}
		}
	}
	deps.Metrics.WatchCircuits(deps.Reliability.Snapshot)
	engine := newEngine()
	registerRoutes(engine, deps)
	return engine, nil
}

// NewHTTPServer returns the listener of the public API.
func NewHTTPServer(deps Dependencies) (*http.Server, error) {
	engine, err := NewEngine(deps)
	if err != nil {
		return nil, err
	}
	return newServer(deps, deps.Config.Address(), engine), nil
}

// NewAdminHTTPServer returns the private listener of production. Readiness and metrics are
// only there, so that a gateway that listens on all addresses does not show them to the
// internet.
func NewAdminHTTPServer(deps Dependencies) (*http.Server, error) {
	deps, err := deps.complete()
	if err != nil {
		return nil, err
	}
	engine := newEngine()
	engine.Use(
		middleware.RequestID(),
		middleware.Runtime(deps.Runtime),
		middleware.WriteTimeout(deps.Runtime),
		middleware.Logger(deps.Logger),
		middleware.Recovery(deps.Logger),
		middleware.BodyLimit(deps.Runtime),
	)
	registerOperations(engine, deps, newOperations(deps))
	return newServer(deps, deps.Config.Observability.Metrics.ListenAddress, engine), nil
}

func newOperations(deps Dependencies) *operations.Handler {
	return operations.New(operations.Deps{
		Runtime: deps.Runtime, Store: deps.Persistence.production, Cache: deps.Cache,
		Drainer: deps.StreamDrainer, Reliability: deps.Reliability, Metrics: deps.Metrics,
	})
}

// newServer returns a listener. Its limits for reading and writing hold until the
// middleware of a request replaces them by finer ones.
func newServer(deps Dependencies, address string, handler http.Handler) *http.Server {
	settings := deps.Config.Server
	server := &http.Server{
		Addr:              address,
		Handler:           handler,
		ReadTimeout:       settings.ReadTimeout,
		ReadHeaderTimeout: settings.ReadHeaderTimeout,
		WriteTimeout:      settings.WriteTimeout,
		IdleTimeout:       settings.IdleTimeout,
		MaxHeaderBytes:    settings.MaxHeaderBytes,
	}
	if deps.Logger != nil {
		server.ErrorLog = slog.NewLogLogger(deps.Logger.Handler(), slog.LevelWarn)
	}
	return server
}
