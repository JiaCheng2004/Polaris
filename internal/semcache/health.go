package semcache

import (
	"sync"
	"time"
)

const (
	maxFailures = 5
	pauseTime   = 30 * time.Second
)

// health pauses lookups after several failures of the embedding model in a row, so
// that requests do not wait for it in vain. After the pause, one more failure is
// enough for the next.
type health struct {
	mu          sync.Mutex
	failures    int
	pausedUntil time.Time
}

func (h *health) paused(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return now.Before(h.pausedUntil)
}

func (h *health) record(ok bool, now time.Time, metrics MetricsSink) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if ok {
		if h.failures >= maxFailures {
			metrics.SetSemcacheDegraded(false)
		}
		h.failures = 0
		return
	}
	h.failures++
	if h.failures >= maxFailures {
		h.pausedUntil = now.Add(pauseTime)
		metrics.SetSemcacheDegraded(true)
	}
}
