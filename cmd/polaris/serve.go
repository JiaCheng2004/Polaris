package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/console"
	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway"
	"github.com/JiaCheng2004/Polaris/internal/gateway/drain"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/JiaCheng2004/Polaris/internal/tooling"
)

const (
	startupTime   = 30 * time.Second
	cachePingTime = 5 * time.Second
	settleTime    = 5 * time.Second // for requests that were cut off, to record their cost
	flushTime     = 5 * time.Second // for usage records and audit events that are still queued

	configQuietTime = 250 * time.Millisecond // editors and orchestrators replace files in several steps
)

// process is a running gateway.
type process struct {
	cfg    *config.Config
	logger *slog.Logger

	database    *database
	cache       cache.Cache
	runtime     *gwruntime.Holder
	reliability *reliability.Manager
	reloader    *gwruntime.Reloader
	watcher     *config.Watcher // of the configuration
	hangup      chan os.Signal  // SIGHUP, which also reloads it

	sessions  *drain.Registry // realtime sessions, which are told to end
	requests  *drain.Registry // requests of the public API, which are only waited for
	listeners []listener
	closers   []closer
}

type listener struct {
	name   string
	server *http.Server
	socket net.Listener
}

type closer struct {
	name  string
	close func() error
}

// serve runs the gateway until ctx ends or a listener fails.
func serve(ctx context.Context, o options, output io.Writer) error {
	p := &process{hangup: make(chan os.Signal, 1), sessions: drain.NewRegistry(), requests: drain.NewRegistry()}
	// Both begin before the configuration is read, so that no change of it is missed.
	signal.Notify(p.hangup, syscall.SIGHUP)
	defer signal.Stop(p.hangup)
	var watchErr error
	p.watcher, watchErr = config.NewWatcher(o.config, configQuietTime)
	defer func() { _ = p.watcher.Close() }()

	cfg, warnings, err := config.LoadWithOptions(o.config, o.load)
	if err != nil {
		return err
	}
	if watchErr != nil {
		return watchErr
	}
	p.cfg = cfg
	var level *slog.LevelVar
	p.logger, level = startLog(cfg.Observability.Logging, warnings, output)
	defer p.close()
	if err := p.start(ctx, o, level); err != nil {
		return err
	}
	return p.run(ctx)
}

// start opens everything that the gateway needs. It fails rather than running with
// something that would not work.
func (p *process) start(ctx context.Context, o options, level *slog.LevelVar) error {
	ctx, cancel := context.WithTimeout(ctx, startupTime)
	defer cancel()
	p.logger.Info("starting polaris", "version", version, "profile", p.cfg.Deployment.Profile, "auth_mode", p.cfg.Auth.Mode)

	var err error
	if p.database, err = openDatabase(ctx, p.cfg, false); err != nil {
		return err
	}
	p.onClose("database", p.database.close)
	if err := p.openCache(ctx); err != nil {
		return err
	}

	registry, warnings, err := provider.New(p.cfg)
	if err != nil {
		return err
	}
	for _, warning := range warnings {
		p.logger.Warn("config warning", "warning", warning)
	}
	if err := files.ValidateCleanupAuthorities(ctx, p.database, p.cfg, registry); err != nil {
		return fmt.Errorf("stored files: %w", err)
	}
	prices, err := pricing.Load(p.cfg.Pricing.File)
	if err != nil {
		return err
	}
	if err := gwruntime.ValidatePrices(p.cfg, registry, prices); err != nil {
		return err
	}
	p.runtime = gwruntime.NewHolderWithPricing(p.cfg, registry, prices)

	tracing, err := obs.Setup(ctx, p.cfg.Observability.Traces, version)
	if err != nil {
		return err
	}
	p.onClose("tracing", func() error { return tracing.Shutdown(context.Background()) })
	recorder := metrics.NewRecorder()
	p.reliability = reliability.NewManager(gwruntime.ReliabilityConfig(p.cfg), recorder)
	p.reloader = &gwruntime.Reloader{
		Path: o.config, Options: o.load,
		Holder: p.runtime, Reliability: p.reliability, LogLevel: level, Logger: p.logger,
	}
	return p.listen(o, p.dependencies(registry, recorder))
}

// openCache tolerates a cache that does not answer: it is optional for everything but
// rate limits that must not fail open, and then /ready reports it until it is back.
func (p *process) openCache(ctx context.Context) error {
	var err error
	if p.cache, err = openCache(p.cfg.Cache); err != nil {
		return err
	}
	p.onClose("cache", p.cache.Close)
	ctx, cancel := context.WithTimeout(ctx, cachePingTime)
	defer cancel()
	if err := p.cache.Ping(ctx); err != nil {
		p.logger.Error("the cache cannot be reached", "error", err)
	}
	return nil
}

// dependencies also starts the loggers for usage and audit, whose queues are written out
// when the process ends.
func (p *process) dependencies(registry *provider.Registry, recorder *metrics.Recorder) gateway.Dependencies {
	flush := func(end func(context.Context) error) func() error {
		return func() error {
			ctx, cancel := context.WithTimeout(context.Background(), flushTime)
			defer cancel()
			return end(ctx)
		}
	}
	queue := store.LoggerConfig{BufferSize: p.cfg.Store.LogBufferSize, FlushInterval: p.cfg.Store.LogFlushInterval}
	usage := store.NewAsyncRequestLogger(p.database, p.logger, queue)
	usage.SetMetrics(recorder)
	p.onClose("usage records", flush(usage.Close))
	var audit *store.AsyncAuditLogger
	if p.cfg.Observability.Audit.Enabled {
		audit = store.NewAsyncAuditLogger(p.database, p.logger, queue)
		audit.SetMetrics(recorder)
		p.onClose("audit events", flush(audit.Close))
	}

	deps := gateway.Dependencies{
		Config:        p.cfg,
		Persistence:   gateway.NewEvaluationPersistence(p.database),
		Cache:         p.cache,
		Registry:      registry,
		Runtime:       p.runtime,
		ToolRegistry:  tooling.NewRegistry(),
		Reliability:   p.reliability,
		StreamDrainer: p.sessions,
		Metrics:       recorder,
		Logger:        p.logger,
		RequestLogger: usage,
		AuditLogger:   audit,
		Version:       version,
	}
	if projects := p.database.projects; projects != nil {
		deps.Persistence = gateway.NewProductionPersistence(p.database)
		deps.Durable = gateway.Durable{
			Authenticator: projects.authenticator,
			Directory:     projects.directory,
			Budgets:       projects.budgets,
			Idempotency:   projects.idempotency,
			Jobs:          projects.jobs,
			Sessions:      projects.sessions,
		}
	}
	return deps
}

// listen opens the ports, so that one that is taken is an error of the start. Requests
// wait in the backlog of the socket until run accepts them.
func (p *process) listen(o options, deps gateway.Dependencies) error {
	public, err := gateway.NewHTTPServer(deps)
	if err != nil {
		return err
	}
	public.Handler = counted(p.requests, public.Handler)
	if err := p.open("api", public); err != nil {
		return err
	}
	if p.cfg.Deployment.Profile == config.DeploymentProduction {
		private, err := gateway.NewAdminHTTPServer(deps)
		if err != nil {
			return err
		}
		if err := p.open("operations", private); err != nil {
			return err
		}
	}
	if !o.console {
		return nil
	}
	pages, ok := console.Handler()
	if !ok {
		return errors.New("this binary does not contain the console: build one that does with `make build-console`, or start without --console")
	}
	return p.open("console", &http.Server{
		Addr: o.consoleAddress, Handler: pages,
		ReadHeaderTimeout: p.cfg.Server.ReadHeaderTimeout, ReadTimeout: p.cfg.Server.ReadTimeout,
		WriteTimeout: p.cfg.Server.WriteTimeout, IdleTimeout: p.cfg.Server.IdleTimeout,
	})
}

func (p *process) open(name string, server *http.Server) error {
	socket, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	p.onClose(name, func() error {
		if err := server.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return err
		}
		if err := socket.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return err
		}
		return nil
	})
	p.listeners = append(p.listeners, listener{name, server, socket})
	p.logger.Info("listening", "listener", name, "address", socket.Addr().String())
	return nil
}

// counted lets the registry know which requests are being handled.
func counted(requests *drain.Registry, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, leave := requests.Join()
		defer leave()
		next.ServeHTTP(w, r)
	})
}

// run serves until ctx ends or a listener fails, and then shuts down.
func (p *process) run(ctx context.Context) error {
	background, stopBackground := context.WithCancel(context.WithoutCancel(ctx))
	defer stopBackground()
	var tasks sync.WaitGroup
	p.work(background, &tasks)

	failed := make(chan error, len(p.listeners))
	for _, l := range p.listeners {
		go func() {
			if err := l.server.Serve(l.socket); !errors.Is(err, http.ErrServerClosed) {
				failed <- fmt.Errorf("%s: %w", l.name, err)
			}
		}()
	}

	var failure error
	select {
	case <-ctx.Done():
		p.logger.Info("shutting down", "reason", context.Cause(ctx))
	case failure = <-failed:
		p.logger.Error("shutting down", "error", failure)
	}
	stopBackground()
	p.shutdown()
	p.join(&tasks)
	return failure
}

// work starts everything that runs besides the requests.
func (p *process) work(ctx context.Context, tasks *sync.WaitGroup) {
	tasks.Go(func() {
		defer contain(p.logger, "watch the configuration")
		p.watcher.Run(ctx, p.hangup, p.reload, func(err error) {
			p.logger.Error("the configuration is not being watched", "error", err)
		})
	})
	tasks.Go(func() {
		defer contain(p.logger, "watch the prices")
		interval := time.Duration(p.cfg.Pricing.ReloadIntervalSeconds) * time.Second
		pricing.Watch(ctx, p.cfg.Pricing.File, interval, p.logger, p.reloader.SetPrices)
	})
	groups := [][]chore{
		telemetryChores(p.database, p.cfg.Store),
		fileChores(p.database, p.runtime, p.reliability),
	}
	if p.database.projects != nil {
		groups = append(groups, projectChores(p.database.projects))
	}
	for _, chores := range groups {
		tasks.Go(func() { maintain(ctx, p.logger, maintenanceInterval, chores) })
	}
}

// reload keeps what is running if the new configuration has a mistake.
func (p *process) reload(trigger string) {
	defer contain(p.logger, "reload the configuration")
	if err := p.reloader.Reload(); err != nil {
		p.logger.Error("the configuration was not reloaded", "trigger", trigger, "error", err)
		return
	}
	p.logger.Info("configuration reloaded", "trigger", trigger)
}

// shutdown lets the work of the gateway end within server.shutdown_timeout. It first
// reports that it is not ready and goes on for a moment, so that load balancers send new
// requests elsewhere. Then it tells realtime sessions to end and waits for them and for
// requests. Whatever is not finished in time is cut off, but still gets to record what it
// has cost.
func (p *process) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), p.cfg.Server.ShutdownTimeout)
	defer cancel()
	p.sessions.SetDraining()
	select {
	case <-time.After(p.cfg.Server.DrainDelay):
	case <-ctx.Done():
	}

	public, others := p.listeners[0], p.listeners[1:]
	var api sync.WaitGroup
	api.Go(func() { p.sessions.Drain(ctx) })
	api.Go(func() { p.finish(ctx, public) })
	api.Wait()
	for _, l := range others { // among them the one for /ready and /metrics, which answers until now
		p.finish(ctx, l)
	}
	settled, cancel := context.WithTimeout(context.Background(), settleTime)
	defer cancel()
	p.requests.Drain(settled)
	if unfinished := p.requests.Sessions(); unfinished > 0 {
		p.logger.Error("requests did not end; the budgets of projects are settled later by another gateway", "requests", unfinished)
	}
}

// finish answers the requests of a listener, or cuts them off when ctx ends.
func (p *process) finish(ctx context.Context, l listener) {
	if err := l.server.Shutdown(ctx); err != nil {
		p.logger.Warn("requests are cut off, because they took too long to finish", "listener", l.name, "error", err)
		_ = l.server.Close()
	}
}

// join waits for the background, whose last statements may still be running.
func (p *process) join(tasks *sync.WaitGroup) {
	ended := make(chan struct{})
	go func() {
		tasks.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(settleTime):
		p.logger.Warn("background work did not end in time")
	}
}

// onClose registers what has to be given up when the process ends.
func (p *process) onClose(name string, end func() error) {
	p.closers = append(p.closers, closer{name, end})
}

// close gives everything up in the reverse order of opening.
func (p *process) close() {
	for _, c := range slices.Backward(p.closers) {
		if err := c.close(); err != nil {
			p.logger.Warn("closing failed", "resource", c.name, "error", err)
		}
	}
}
