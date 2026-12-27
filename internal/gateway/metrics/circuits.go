package metrics

import (
	"sync/atomic"

	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/prometheus/client_golang/prometheus"
)

const connectionCircuit = "An empty model stands for the connection to the provider."

var (
	circuitHealth = prometheus.NewDesc("polaris_provider_health_score",
		"Share of recent requests to a model that succeeded, or 0 unless its circuit is closed. "+connectionCircuit,
		[]string{"provider", "model"}, nil)
	circuitState = prometheus.NewDesc("polaris_breaker_state",
		"Circuit-breaker state per model (0=closed, 1=open, 2=half_open). "+connectionCircuit,
		[]string{"provider", "model"}, nil)
)

// circuitCollector reads the circuits when Prometheus asks for them. Their
// health changes as time passes, not only when a request ends.
type circuitCollector struct {
	snapshot atomic.Pointer[func() []reliability.View]
}

// WatchCircuits exports the circuits that snapshot returns, instead of those of
// an earlier call.
func (r *Recorder) WatchCircuits(snapshot func() []reliability.View) {
	if r != nil {
		r.circuits.snapshot.Store(&snapshot)
	}
}

func (c *circuitCollector) Describe(descriptions chan<- *prometheus.Desc) {
	descriptions <- circuitHealth
	descriptions <- circuitState
}

func (c *circuitCollector) Collect(metrics chan<- prometheus.Metric) {
	snapshot := c.snapshot.Load()
	if snapshot == nil {
		return
	}
	for _, view := range (*snapshot)() {
		provider := normalizeProvider(view.Provider)
		metrics <- prometheus.MustNewConstMetric(circuitHealth, prometheus.GaugeValue, view.Score, provider, view.Model)
		metrics <- prometheus.MustNewConstMetric(circuitState, prometheus.GaugeValue, float64(view.Breaker), provider, view.Model)
	}
}
