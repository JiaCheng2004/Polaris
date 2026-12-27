// Package routing decides in which order to try the models that could serve a
// request.
package routing

import (
	"cmp"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Strategies. Any other name means the static one.
const (
	Static        = "static"         // the configured order
	RoundRobin    = "round_robin"    // every model takes its turn
	LeastLatency  = "least_latency"  // the shortest time until an answer, retries included
	CostOptimized = "cost_optimized" // the lowest price
	Adaptive      = "adaptive"       // the best mixture of success, latency and price
)

// Candidate is a model that could serve the request.
type Candidate struct {
	Refused   bool          // it would not be admitted now
	ErrorRate float64       // share of its recent requests that failed
	Latency   time.Duration // until it begins to answer, or 0 if unknown
	Inflight  int           // how many requests it is serving
	Price     float64       // of a typical request, or infinite if unknown
}

// Weights sets how much each quality counts for the adaptive strategy. If all
// are 0 the defaults apply.
type Weights struct{ Success, Latency, Cost float64 }

// Router orders candidates. The zero value is ready to use.
type Router struct {
	turns sync.Map // route -> *atomic.Int64
}

// Order returns the positions of candidates in the order in which to try them.
// Unless the order is static, those that would be refused come last. They are
// never left out, because the refusal can end at any time. Route names the
// request whose turns the round-robin strategy counts.
func (r *Router) Order(route, strategy string, candidates []Candidate, weights Weights) []int {
	order := make([]int, len(candidates))
	for i := range order {
		order[i] = i
	}
	var rate func([]Candidate, Weights) []float64
	switch strategy {
	case RoundRobin:
		rate = equal
	case LeastLatency:
		rate = byLatency
	case CostOptimized:
		rate = byPrice
	case Adaptive:
		rate = byMixture
	default:
		return order
	}

	ratings := rate(candidates, weights) // the lowest is the best
	slices.SortStableFunc(order, func(a, b int) int {
		if refused := candidates[a].Refused; refused != candidates[b].Refused {
			if refused {
				return 1
			}
			return -1
		}
		return cmp.Compare(ratings[a], ratings[b])
	})
	if strategy == RoundRobin {
		order = r.rotate(route, order, candidates)
	}
	return order
}

// rotate moves the turn on among the candidates that would be admitted.
func (r *Router) rotate(route string, order []int, candidates []Candidate) []int {
	available := slices.IndexFunc(order, func(i int) bool { return candidates[i].Refused })
	if available < 0 {
		available = len(order)
	}
	if available < 2 {
		return order
	}
	turn, _ := r.turns.LoadOrStore(route, new(atomic.Int64))
	first := int((turn.(*atomic.Int64).Add(1) - 1) % int64(available))
	return slices.Concat(order[first:available], order[:first], order[available:])
}

func equal(candidates []Candidate, _ Weights) []float64 { return make([]float64, len(candidates)) }

// byLatency expects a model that fails every second time to need two attempts.
func byLatency(candidates []Candidate, _ Weights) []float64 {
	ratings := make([]float64, len(candidates))
	for i, c := range candidates {
		ratings[i] = c.latency() / (1 - c.ErrorRate)
	}
	return ratings
}

func byPrice(candidates []Candidate, _ Weights) []float64 {
	ratings := make([]float64, len(candidates))
	for i, c := range candidates {
		ratings[i] = c.Price
	}
	return ratings
}

func byMixture(candidates []Candidate, weights Weights) []float64 {
	if weights == (Weights{}) {
		weights = Weights{Success: 0.5, Latency: 0.3, Cost: 0.2}
	}
	var slowest, dearest float64
	for _, c := range candidates {
		if latency := c.latency(); !math.IsInf(latency, 1) {
			slowest = max(slowest, latency)
		}
		if !math.IsInf(c.Price, 1) {
			dearest = max(dearest, c.Price)
		}
	}
	ratings := make([]float64, len(candidates))
	for i, c := range candidates {
		ratings[i] = weights.Success*c.ErrorRate +
			weights.Latency*share(c.latency(), slowest) +
			weights.Cost*share(c.Price, dearest)
	}
	return ratings
}

// latency returns seconds. A model that nothing is known about gets the best
// value, because only a request can tell. As soon as one is on its way, or if
// all have failed, the model gets the worst value: it must not draw the entire
// traffic before it has proven itself.
func (c Candidate) latency() float64 {
	switch {
	case c.Latency > 0:
		return c.Latency.Seconds()
	case c.Inflight == 0 && c.ErrorRate == 0:
		return 0
	default:
		return math.Inf(1)
	}
}

// share maps a value to the range from 0 to 1, where 1 is as bad as largest.
func share(value, largest float64) float64 {
	switch {
	case value == 0:
		return 0
	case math.IsInf(value, 1) || largest == 0:
		return 1
	default:
		return value / largest
	}
}
