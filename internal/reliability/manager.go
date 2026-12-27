// Package reliability keeps requests away from providers and models that fail.
// It learns from how requests end, limits how many run at once, and bounds the
// load that retries add.
//
// A Manager lives as long as the process, so a configuration reload does not
// forget what it has learned.
package reliability

import (
	"cmp"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution"
)

// MetricsSink counts what a Manager does. An empty model stands for the
// connection to the provider.
type MetricsSink interface {
	IncBreakerTransition(provider, model, from, to string)
	IncShed(provider, reason string)
	IncRetryBudgetExhausted(provider string)
}

type noMetrics struct{}

func (noMetrics) IncBreakerTransition(string, string, string, string) {}
func (noMetrics) IncShed(string, string)                              {}
func (noMetrics) IncRetryBudgetExhausted(string)                      {}

// Config holds the settings that a reload can change.
type Config struct {
	Shed             ShedConfig
	Breaker          BreakerConfig
	RetryBudgetRatio float64 // retries per recent success, or 0 for the default
}

// ShedConfig limits how many requests run at once. A limit of 0 is none.
type ShedConfig struct {
	Enabled                bool
	GlobalMaxInflight      int
	PerProviderMaxInflight int
}

func (c Config) normalized() *Config {
	c.Breaker = c.Breaker.withDefaults()
	if c.RetryBudgetRatio <= 0 {
		c.RetryBudgetRatio = 0.2
	}
	if !c.Shed.Enabled {
		c.Shed = ShedConfig{}
	}
	return &c
}

// refusal is the reason for not admitting a request, as metrics name it.
type refusal string

const (
	circuitOpen  refusal = "breaker_open"
	providerFull refusal = "provider_full"
	gatewayFull  refusal = "global_full"
)

// target is a model of a provider, or with an empty model the connection to it.
type target struct{ provider, model string }

// Manager implements execution.Gate for all providers.
type Manager struct {
	circuits sync.Map // target -> *circuit
	config   atomic.Pointer[Config]
	metrics  MetricsSink
	retries  retryBudget
	requests atomic.Int64 // that the gateway is serving
	now      func() time.Time
}

// NewManager returns a manager. Metrics may be nil.
func NewManager(cfg Config, metrics MetricsSink) *Manager {
	if metrics == nil {
		metrics = noMetrics{}
	}
	m := &Manager{metrics: metrics, now: time.Now}
	m.Reconfigure(cfg)
	return m
}

// Reconfigure applies new settings to everything that happens from now on.
func (m *Manager) Reconfigure(cfg Config) { m.config.Store(cfg.normalized()) }

// Admit implements execution.Gate. A request has to pass the circuit of the
// provider's connection, which also limits how many run at once, and then the
// one of its model.
func (m *Manager) Admit(provider, model string) (execution.Admission, error) {
	now, cfg := m.now(), m.config.Load()
	admitted := &admission{manager: m}
	var reason refusal
	if admitted.connection, reason = m.circuit(provider, "").admit(now, cfg.Breaker, cfg.Shed.PerProviderMaxInflight); reason != "" {
		return nil, m.refuse(provider, provider, reason)
	}
	if model != "" {
		if admitted.model, reason = m.circuit(provider, model).admit(now, cfg.Breaker, 0); reason != "" {
			admitted.connection.settle(unknown, 0, now, cfg.Breaker)
			return nil, m.refuse(provider, model, reason)
		}
	}
	return admitted, nil
}

func (m *Manager) refuse(provider, name string, reason refusal) error {
	m.metrics.IncShed(provider, string(reason))
	return fmt.Errorf("%s: %s", name, reason)
}

// admission carries the outcome of one request back to its circuits.
type admission struct {
	manager    *Manager
	connection ticket
	model      ticket
}

func (a *admission) Streaming() {
	now, cfg := a.manager.now(), a.manager.config.Load()
	a.connection.began(now, cfg.Breaker)
	a.model.began(now, cfg.Breaker)
}

func (a *admission) Finish(outcome execution.Outcome) {
	now, cfg := a.manager.now(), a.manager.config.Load()
	result, latency := judgeModel(outcome), outcome.Latency
	if result == succeeded {
		a.manager.retries.succeeded(now)
	} else {
		latency = 0
	}
	a.connection.settle(judgeConnection(outcome), latency, now, cfg.Breaker)
	a.model.settle(result, latency, now, cfg.Breaker)
}

// AllowRetry implements execution.Gate. All providers share one budget.
func (m *Manager) AllowRetry(provider string) bool {
	if m.retries.take(m.now(), m.config.Load().RetryBudgetRatio) {
		return true
	}
	m.metrics.IncRetryBudgetExhausted(provider)
	return false
}

// AdmitGlobal counts a request to the gateway, and refuses it if too many are
// running. The caller must call release once, unless the request was refused.
func (m *Manager) AdmitGlobal() (release func(), admitted bool) {
	running := m.requests.Add(1)
	if limit := m.config.Load().Shed.GlobalMaxInflight; limit > 0 && running > int64(limit) {
		m.requests.Add(-1)
		m.metrics.IncShed("global", string(gatewayFull))
		return nil, false
	}
	return func() { m.requests.Add(-1) }, true
}

// Health is how requests to a model have fared lately. The zero value means that
// nothing is known.
type Health struct {
	Refused   bool          // a request sent now would not be admitted
	ErrorRate float64       // of the model and of the connection to its provider
	Latency   time.Duration // until a response begins, or 0 if unknown
	Inflight  int           // requests to the model that are running
}

// Health describes a model to a router.
func (m *Manager) Health(provider, model string) Health {
	now, cfg := m.now(), m.config.Load()
	connection := m.known(provider, "").read(now, cfg.Breaker, cfg.Shed.PerProviderMaxInflight)
	own := m.known(provider, model).read(now, cfg.Breaker, 0)
	return Health{
		Refused:   connection.refusal != "" || own.refusal != "",
		ErrorRate: 1 - (1-connection.errorRate)*(1-own.errorRate),
		Latency:   own.latency,
		Inflight:  own.inflight,
	}
}

// View describes a circuit to operators. An empty model stands for the
// connection to the provider, which counts the requests to all its models.
type View struct {
	Provider  string  `json:"provider"`
	Model     string  `json:"model,omitempty"`
	Samples   int     `json:"samples"`
	ErrorRate float64 `json:"error_rate"`
	LatencyMs float64 `json:"ewma_latency_ms"`
	Score     float64 `json:"health_score"` // share of successful requests, or 0 unless closed
	Breaker   State   `json:"breaker"`
	Inflight  int     `json:"inflight"`
}

// Snapshot returns the circuits that have seen requests lately or are not
// closed, sorted by name.
func (m *Manager) Snapshot() []View {
	now, cfg := m.now(), m.config.Load()
	var views []View
	m.circuits.Range(func(key, value any) bool {
		r := value.(*circuit).read(now, cfg.Breaker, 0)
		if r.state == Closed && r.samples == 0 && r.inflight == 0 {
			return true
		}
		view := View{
			Provider: key.(target).provider, Model: key.(target).model,
			Samples: r.samples, ErrorRate: r.errorRate, LatencyMs: float64(r.latency) / float64(time.Millisecond),
			Breaker: r.state, Inflight: r.inflight,
		}
		if r.state == Closed {
			view.Score = 1 - r.errorRate
		}
		views = append(views, view)
		return true
	})
	slices.SortFunc(views, func(a, b View) int {
		return cmp.Or(cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Model, b.Model))
	})
	return views
}

func (m *Manager) circuit(provider, model string) *circuit {
	if existing := m.known(provider, model); existing != nil {
		return existing
	}
	created := &circuit{provider: provider, model: model, metrics: m.metrics, created: m.now()}
	kept, _ := m.circuits.LoadOrStore(target{provider, model}, created)
	return kept.(*circuit)
}

// known returns nil for a target that no request was sent to.
func (m *Manager) known(provider, model string) *circuit {
	existing, _ := m.circuits.Load(target{provider, model})
	c, _ := existing.(*circuit)
	return c
}
