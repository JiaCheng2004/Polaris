// Package executiontest records provider attempts in tests.
package executiontest

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/execution"
)

// Gate admits every attempt and records what happens to it.
type Gate struct {
	Refusal   error // if set, no attempt is admitted
	NoRetries bool

	mu       sync.Mutex
	events   []string
	outcomes []execution.Outcome
}

// Record returns a context whose provider attempts are recorded.
func Record(ctx context.Context) (context.Context, *Gate) {
	gate := &Gate{}
	return execution.WithGate(ctx, gate), gate
}

// Admit implements execution.Gate.
func (g *Gate) Admit(provider, model string) (execution.Admission, error) {
	g.add("admit " + provider + " " + model)
	if g.Refusal != nil {
		return nil, g.Refusal
	}
	return admission{g}, nil
}

// AllowRetry implements execution.Gate.
func (g *Gate) AllowRetry(provider string) bool {
	g.add("retry " + provider)
	return !g.NoRetries
}

// Events lists the calls in order: "admit <provider> <model>", "retry
// <provider>", "streaming" and "finish".
func (g *Gate) Events() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.events)
}

// Outcomes returns how the attempts ended, in the order they did.
func (g *Gate) Outcomes() []execution.Outcome {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.outcomes)
}

// Only returns the outcome of the only attempt, and fails the test if there was
// not exactly one.
func (g *Gate) Only(t testing.TB) execution.Outcome {
	t.Helper()
	outcomes := g.Outcomes()
	if len(outcomes) != 1 {
		t.Fatalf("%d attempts ended, want 1: %+v", len(outcomes), outcomes)
	}
	return outcomes[0]
}

func (g *Gate) add(event string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.events = append(g.events, event)
}

type admission struct{ gate *Gate }

func (a admission) Streaming() { a.gate.add("streaming") }

func (a admission) Finish(outcome execution.Outcome) {
	a.gate.mu.Lock()
	defer a.gate.mu.Unlock()
	a.gate.events = append(a.gate.events, "finish")
	a.gate.outcomes = append(a.gate.outcomes, outcome)
}
