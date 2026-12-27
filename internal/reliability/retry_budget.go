package reliability

import (
	"math"
	"sync"
	"time"
)

const (
	retryHalfLife = 10 * time.Second
	// minRetries lets a gateway that has just started or has little traffic
	// recover from single failures. It holds for every replica.
	minRetries = 10
)

// retryBudget limits retries to a share of the recent successes, so that they do
// not multiply the load on providers during an outage.
type retryBudget struct {
	mu        sync.Mutex
	successes float64
	retries   float64
	updated   time.Time
}

func (b *retryBudget) succeeded(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.decay(now)
	b.successes++
}

// take spends one retry, if the budget still has one.
func (b *retryBudget) take(now time.Time, ratio float64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.decay(now)
	if b.retries+1 > ratio*b.successes+minRetries {
		return false
	}
	b.retries++
	return true
}

func (b *retryBudget) decay(now time.Time) {
	if elapsed := now.Sub(b.updated); elapsed > 0 {
		remaining := math.Exp2(-float64(elapsed) / float64(retryHalfLife))
		b.successes *= remaining
		b.retries *= remaining
		b.updated = now
	}
}
