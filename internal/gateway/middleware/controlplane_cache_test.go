package middleware

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

type policyCountingStore struct {
	calls    atomic.Int32
	policies []store.Policy
}

func (s *policyCountingStore) ListPolicies(_ context.Context, _ string) ([]store.Policy, error) {
	s.calls.Add(1)
	return s.policies, nil
}

func TestAggregateProjectPoliciesCaches(t *testing.T) {
	fake := &policyCountingStore{policies: []store.Policy{{AllowedModels: []string{"openai/gpt-6.2-sol"}}}}
	cache := store.NewTTLCache[projectPolicies](time.Minute)

	first, err := aggregateProjectPolicies(context.Background(), fake, "proj_1", cache)
	if err != nil {
		t.Fatalf("aggregate error = %v", err)
	}
	if !slices.Equal(first.models, []string{"openai/gpt-6.2-sol"}) {
		t.Fatalf("models = %v", first.models)
	}

	// Second call for the same project must hit the cache (no extra ListPolicies).
	second, _ := aggregateProjectPolicies(context.Background(), fake, "proj_1", cache)
	if !slices.Equal(second.models, first.models) {
		t.Fatalf("cached models = %v", second.models)
	}
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("ListPolicies called %d times, want 1 (second call should be cached)", got)
	}

	// A different project is a cache miss.
	_, _ = aggregateProjectPolicies(context.Background(), fake, "proj_2", cache)
	if got := fake.calls.Load(); got != 2 {
		t.Fatalf("ListPolicies called %d times, want 2 (distinct project)", got)
	}
}

func TestAggregateProjectPoliciesCachesEmpty(t *testing.T) {
	fake := &policyCountingStore{policies: nil}
	cache := store.NewTTLCache[projectPolicies](time.Minute)

	_, _ = aggregateProjectPolicies(context.Background(), fake, "proj", cache)
	_, _ = aggregateProjectPolicies(context.Background(), fake, "proj", cache)
	if got := fake.calls.Load(); got != 1 {
		t.Fatalf("empty policy result should be cached; ListPolicies called %d times, want 1", got)
	}
}
