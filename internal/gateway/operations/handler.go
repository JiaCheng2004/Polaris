// Package operations serves what operators and orchestrators watch a gateway with:
// liveness, readiness, and metrics.
package operations

import (
	"context"
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/drain"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/gin-gonic/gin"
)

// checkTimeout is how long a dependency may take to answer before it counts as
// unavailable.
const checkTimeout = 2 * time.Second

// Dependency is a server that the gateway needs, such as its database.
type Dependency interface {
	Ping(ctx context.Context) error
}

// Deps is what a Handler watches. Drainer and Reliability may be nil.
type Deps struct {
	Runtime     *gwruntime.Holder
	Store       Dependency
	Cache       Dependency
	Drainer     *drain.Registry
	Reliability *reliability.Manager
	Metrics     *metrics.Recorder
}

// Handler serves the operational endpoints.
type Handler struct{ deps Deps }

// New returns a Handler.
func New(deps Deps) *Handler { return &Handler{deps: deps} }

// Live handles GET /health. It does not look at any dependency, because restarting the
// process would not repair one.
func (h *Handler) Live(c *gin.Context) error {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
	return nil
}

// readiness tells whether to send requests to this process, and why not. Everybody can
// read it in evaluation, so it says what is unavailable, but not why.
type readiness struct {
	Status      string             `json:"status"` // ready or not_ready
	Store       string             `json:"store"`
	Cache       string             `json:"cache"`
	Providers   int                `json:"providers"`
	Operations  coverage           `json:"operations"`
	Reliability []reliability.View `json:"reliability,omitempty"` // what recent requests have shown
}

// coverage counts the operations that the enabled models need, and those of them that
// the certification rules admit.
type coverage struct {
	Status   string `json:"status"` // ok or incomplete
	Required int    `json:"required"`
	Eligible int    `json:"eligible"`
}

// Ready handles GET /ready.
func (h *Handler) Ready(c *gin.Context) error {
	if h.deps.Drainer != nil && h.deps.Drainer.Draining() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "draining"})
		return nil
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), checkTimeout)
	defer cancel()
	store, cache := check(ctx, h.deps.Store), check(ctx, h.deps.Cache)
	report := readiness{Store: <-store, Cache: <-cache, Operations: coverage{Status: "incomplete"}}

	ready := report.Store == "ok"
	if snapshot := middleware.RuntimeSnapshot(c, h.deps.Runtime); snapshot != nil && snapshot.Registry != nil {
		// Requests can do without the cache unless the rate limiter has to fail closed.
		if limits := snapshot.Config.Cache.RateLimit; limits.Enabled && limits.FailMode == "closed" {
			ready = ready && report.Cache == "ok"
		}
		report.Providers = snapshot.Registry.ProviderCount()
		operations := snapshot.Registry.RequiredOperationCoverage()
		report.Operations.Required, report.Operations.Eligible = operations.Required, operations.Eligible
		if len(operations.Errors) == 0 {
			report.Operations.Status = "ok"
		}
	}
	if h.deps.Reliability != nil {
		report.Reliability = h.deps.Reliability.Snapshot()
	}

	if ready && report.Operations.Status == "ok" { // which needs at least one model
		report.Status = "ready"
		c.JSON(http.StatusOK, report)
		return nil
	}
	report.Status = "not_ready"
	c.JSON(http.StatusServiceUnavailable, report)
	return nil
}

// check asks a dependency whether it works and sends ok or unavailable.
func check(ctx context.Context, dependency Dependency) <-chan string {
	answer := make(chan string, 1)
	go func() {
		if dependency == nil || dependency.Ping(ctx) != nil {
			answer <- "unavailable"
			return
		}
		answer <- "ok"
	}()
	return answer
}

// Metrics handles GET on the configured metrics path.
func (h *Handler) Metrics(c *gin.Context) error {
	snapshot := middleware.RuntimeSnapshot(c, h.deps.Runtime)
	if snapshot == nil || !snapshot.Config.Observability.Metrics.Enabled {
		return apierror.NewError(http.StatusNotFound, "invalid_request_error", "metrics_disabled", "", "Metrics are disabled.")
	}
	h.deps.Metrics.Handler().ServeHTTP(c.Writer, c.Request)
	return nil
}
