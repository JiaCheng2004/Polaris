package guardrails

import (
	"context"
	"strings"
	"sync"
	"testing"
)

func compile(t testing.TB, options Options, policies ...Policy) *Set {
	t.Helper()
	set, err := Compile(policies, options)
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	return set
}

// using returns a policy for both phases of every model.
func using(action Action, detectors ...DetectorSpec) Policy {
	return Policy{Name: "policy", Phase: PhaseBoth, Action: action, Detectors: detectors}
}

func selectPolicies(t testing.TB, options Options, policies ...Policy) *Selection {
	t.Helper()
	return compile(t, options, policies...).Select(PhaseResponse, "openai/gpt-6.2-sol")
}

func evaluate(s *Selection, texts ...string) Verdict {
	contents := make([]Content, len(texts))
	for i, text := range texts {
		contents[i].Text = text
	}
	return s.Evaluate(context.Background(), contents)
}

// matches returns "type=matched text" for everything that one detector finds.
func matches(t testing.TB, spec DetectorSpec, text string) []string {
	t.Helper()
	found := []string{}
	for _, f := range evaluate(selectPolicies(t, Options{}, using(ActionObserve, spec)), text).Findings {
		found = append(found, f.Type+"="+text[f.Start:f.End])
	}
	return found
}

// write feeds the pieces to a new stream.
func write(s *Selection, pieces ...string) (out string, blocked bool, verdict Verdict) {
	stream := s.Stream(context.Background())
	var released strings.Builder
	for _, piece := range pieces {
		text, blocked := stream.Write(piece)
		released.WriteString(text)
		if blocked {
			return released.String(), true, stream.Verdict()
		}
	}
	text, blocked := stream.Flush()
	released.WriteString(text)
	return released.String(), blocked, stream.Verdict()
}

// pieces splits text into parts of size bytes.
func pieces(text string, size int) []string {
	var parts []string
	for len(text) > size {
		parts = append(parts, text[:size])
		text = text[size:]
	}
	return append(parts, text)
}

// recorder counts what the package reports.
type recorder struct {
	mu        sync.Mutex
	counts    map[string]int // by detector/action/phase
	latencies int
}

func (r *recorder) IncGuardrailEvaluation(detector, action, phase string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	r.counts[detector+"/"+action+"/"+phase]++
}

func (r *recorder) ObserveGuardrailLatency(float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.latencies++
}
