package routing

import (
	"math"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestOrder(t *testing.T) {
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	unknown := math.Inf(1)
	tests := []struct {
		name       string
		strategy   string
		candidates []Candidate
		weights    Weights
		want       []int
	}{
		{name: "nothing", strategy: Adaptive, want: []int{}},
		{name: "one", strategy: RoundRobin, candidates: []Candidate{{Refused: true}}, want: []int{0}},
		{name: "static ignores everything", strategy: Static, candidates: []Candidate{{Refused: true}, {Price: 2}, {Price: 1}}, want: []int{0, 1, 2}},
		{name: "no strategy", candidates: []Candidate{{Refused: true}, {}}, want: []int{0, 1}},
		{name: "unknown strategy", strategy: "weighted", candidates: []Candidate{{Refused: true}, {}}, want: []int{0, 1}},

		{name: "fastest first", strategy: LeastLatency, candidates: []Candidate{{Latency: ms(300)}, {Latency: ms(100)}, {Latency: ms(200)}}, want: []int{1, 2, 0}},
		{name: "equal models keep their order", strategy: LeastLatency, candidates: []Candidate{{Latency: ms(100)}, {Latency: ms(100)}, {Latency: ms(50)}}, want: []int{2, 0, 1}},
		{name: "refused last", strategy: LeastLatency, candidates: []Candidate{{Latency: ms(10), Refused: true}, {Latency: ms(5), Refused: true}, {Latency: ms(200)}, {Latency: ms(100)}}, want: []int{3, 2, 1, 0}},
		{name: "failures cost time", strategy: LeastLatency, candidates: []Candidate{{Latency: ms(100), ErrorRate: 0.75}, {Latency: ms(300)}}, want: []int{1, 0}},
		{name: "unknown model is tried", strategy: LeastLatency, candidates: []Candidate{{Latency: ms(100)}, {}}, want: []int{1, 0}},
		{name: "unknown model is tried once", strategy: LeastLatency, candidates: []Candidate{{Latency: ms(900)}, {Inflight: 1}}, want: []int{0, 1}},
		{name: "model that only fails", strategy: LeastLatency, candidates: []Candidate{{ErrorRate: 1}, {Latency: ms(900), ErrorRate: 0.4}}, want: []int{1, 0}},
		{name: "model that has just begun to fail", strategy: LeastLatency, candidates: []Candidate{{ErrorRate: 1, Latency: ms(1)}, {Latency: ms(900)}}, want: []int{1, 0}},

		{name: "cheapest first", strategy: CostOptimized, candidates: []Candidate{{Price: 3}, {Price: 1}, {Price: 2}}, want: []int{1, 2, 0}},
		{name: "free first and unknown price last", strategy: CostOptimized, candidates: []Candidate{{Price: unknown}, {Price: 9}, {}, {Price: 1, Refused: true}}, want: []int{2, 1, 0, 3}},

		{name: "mixture of success", strategy: Adaptive, candidates: []Candidate{{ErrorRate: 0.8, Latency: ms(100), Price: 1}, {ErrorRate: 0.1, Latency: ms(100), Price: 1}}, want: []int{1, 0}},
		{name: "mixture of latency", strategy: Adaptive, candidates: []Candidate{{Latency: ms(200), Price: 1}, {Latency: ms(100), Price: 1}}, want: []int{1, 0}},
		{name: "mixture of price", strategy: Adaptive, candidates: []Candidate{{Latency: ms(100), Price: 0.02}, {Latency: ms(100), Price: 0.01}, {Latency: ms(100), Price: unknown}, {Latency: ms(100)}}, want: []int{3, 1, 0, 2}},
		{name: "mixture of unknown prices", strategy: Adaptive, candidates: []Candidate{{Latency: ms(200), Price: unknown}, {Latency: ms(100), Price: unknown}}, want: []int{1, 0}},
		{name: "mixture of free models", strategy: Adaptive, candidates: []Candidate{{Latency: ms(200)}, {Latency: ms(100)}}, want: []int{1, 0}},
		{name: "success outweighs price", strategy: Adaptive, candidates: []Candidate{{ErrorRate: 0.6, Latency: ms(100), Price: 0.001}, {Latency: ms(100), Price: 1}}, want: []int{1, 0}},
		{name: "weights", strategy: Adaptive, weights: Weights{Cost: 1}, candidates: []Candidate{{Price: 1}, {ErrorRate: 1, Latency: ms(9000), Price: 0.5}}, want: []int{1, 0}},
		{name: "mixture tries an unknown model once", strategy: Adaptive, candidates: []Candidate{{Latency: ms(100), Price: 1}, {Price: 1}, {Price: 1, Inflight: 1}}, want: []int{1, 0, 2}},
		{name: "mixture without any knowledge", strategy: Adaptive, candidates: []Candidate{{}, {}}, want: []int{0, 1}},
		{name: "mixture of models under way", strategy: Adaptive, candidates: []Candidate{{Inflight: 2}, {Inflight: 1}, {}}, want: []int{2, 0, 1}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			before := slices.Clone(test.candidates)
			var router Router
			if got := router.Order("route", test.strategy, test.candidates, test.weights); !slices.Equal(got, test.want) {
				t.Fatalf("Order() = %v, want %v", got, test.want)
			}
			if !slices.Equal(before, test.candidates) {
				t.Fatalf("the candidates changed to %+v", test.candidates)
			}
		})
	}
}

func TestRoundRobin(t *testing.T) {
	var router Router
	three := make([]Candidate, 3)
	for turn, want := range [][]int{{0, 1, 2}, {1, 2, 0}, {2, 0, 1}, {0, 1, 2}} {
		if got := router.Order("a", RoundRobin, three, Weights{}); !slices.Equal(got, want) {
			t.Fatalf("turn %d: %v, want %v", turn, got, want)
		}
	}
	if got := router.Order("b", RoundRobin, three, Weights{}); got[0] != 0 {
		t.Fatalf("the turns of another route count: %v", got)
	}
	three[1].Refused = true
	for turn, want := range [][]int{{0, 2, 1}, {2, 0, 1}, {0, 2, 1}} {
		if got := router.Order("a", RoundRobin, three, Weights{}); !slices.Equal(got, want) {
			t.Fatalf("turn %d without one model: %v, want %v", turn, got, want)
		}
	}
}

func TestRoundRobinSharesConcurrentRequests(t *testing.T) {
	var (
		router Router
		group  sync.WaitGroup
		mu     sync.Mutex
		first  = map[int]int{}
	)
	for range 300 {
		group.Go(func() {
			order := router.Order("route", RoundRobin, make([]Candidate, 3), Weights{})
			mu.Lock()
			defer mu.Unlock()
			first[order[0]]++
		})
	}
	group.Wait()
	if first[0] != 100 || first[1] != 100 || first[2] != 100 {
		t.Fatalf("shares = %v, want 100 each", first)
	}
}

func BenchmarkOrderAdaptive(b *testing.B) {
	var router Router
	candidates := []Candidate{
		{ErrorRate: 0.1, Latency: 200 * time.Millisecond, Price: 0.03},
		{ErrorRate: 0.05, Latency: 150 * time.Millisecond, Price: 0.02},
		{ErrorRate: 0.2, Latency: 90 * time.Millisecond, Price: 0.001},
	}
	b.ReportAllocs()
	for b.Loop() {
		router.Order("route", Adaptive, candidates, Weights{})
	}
}
