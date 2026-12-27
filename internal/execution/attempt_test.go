package execution

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type fakeGate struct {
	refusal   error
	noRetries bool
	calls     []string
	outcomes  []Outcome
}

func (g *fakeGate) Admit(provider, model string) (Admission, error) {
	g.calls = append(g.calls, "admit "+provider+" "+model)
	return g, g.refusal
}

func (g *fakeGate) AllowRetry(provider string) bool {
	g.calls = append(g.calls, "retry "+provider)
	return !g.noRetries
}

func (g *fakeGate) Streaming() { g.calls = append(g.calls, "streaming") }

func (g *fakeGate) Finish(outcome Outcome) {
	g.calls = append(g.calls, "finish")
	g.outcomes = append(g.outcomes, outcome)
}

func begin(t *testing.T, ctx context.Context) *Attempt {
	t.Helper()
	attempt, err := Begin(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	return attempt
}

func TestAttemptReportsItsOutcomeOnce(t *testing.T) {
	gate := &fakeGate{}
	ctx, cancel := WithScope(WithModel(WithGate(context.Background(), gate), "acme/large"), 1, time.Minute, time.Minute)
	defer cancel()

	attempt := begin(t, ctx)
	attempt.Responded(200)
	attempt.Streaming()
	attempt.Finish()
	attempt.Finish()
	attempt.Fail(errors.New("too late"))

	if want := []string{"admit acme acme/large", "streaming", "finish"}; !reflect.DeepEqual(gate.calls, want) {
		t.Fatalf("calls = %q, want %q", gate.calls, want)
	}
	outcome := gate.outcomes[0]
	if outcome.Latency <= 0 {
		t.Fatalf("latency = %v", outcome.Latency)
	}
	outcome.Latency = 0
	if want := (Outcome{Status: 200}); outcome != want {
		t.Fatalf("outcome = %+v, want %+v", outcome, want)
	}
	if used := Attempts(ctx); used != 1 {
		t.Fatalf("%d attempts used, want 1", used)
	}
}

func TestOnlyTheFirstFailureCounts(t *testing.T) {
	first, second := errors.New("first"), errors.New("second")
	gate := &fakeGate{}
	attempt := begin(t, WithGate(context.Background(), gate))
	attempt.Fail(nil)
	attempt.FailUnreachable(first)
	attempt.Fail(second)
	attempt.Finish()
	if want := (Outcome{Err: first, Unreachable: true}); gate.outcomes[0] != want {
		t.Fatalf("outcome = %+v, want %+v", gate.outcomes[0], want)
	}
}

func TestRefusedAttemptsSendNothing(t *testing.T) {
	refusal := errors.New("circuit open")
	gate := &fakeGate{refusal: refusal}
	ctx, cancel := WithScope(WithGate(context.Background(), gate), 1, time.Minute, time.Minute)
	defer cancel()
	if _, err := Begin(ctx, "acme"); !errors.Is(err, ErrProviderAdmissionRejected) || !errors.Is(err, refusal) {
		t.Fatalf("Begin() = %v", err)
	}
	if used := Attempts(ctx); used != 0 || len(gate.outcomes) != 0 {
		t.Fatalf("a refused attempt used %d attempts and reported %+v", used, gate.outcomes)
	}

	gate.refusal = nil
	if err := AcquireOutboundAttempt(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := Begin(ctx, "acme"); !errors.Is(err, ErrAttemptBudgetExhausted) {
		t.Fatalf("Begin() = %v, want an exhausted budget", err)
	}
	if want := (Outcome{Err: ErrAttemptBudgetExhausted, Local: true}); len(gate.outcomes) != 1 || gate.outcomes[0] != want {
		t.Fatalf("outcomes = %+v, want one %+v", gate.outcomes, want)
	}
}

// Whatever happens after the caller has left, or after the request's deadline,
// says nothing about the provider.
func TestTheEndOfTheRequestIsNotHeldAgainstTheProvider(t *testing.T) {
	cancelled := func(ctx context.Context) context.Context {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return ctx
	}
	expired := func(ctx context.Context) context.Context {
		ctx, cancel := WithScope(ctx, 5, time.Nanosecond, time.Minute)
		cancel()
		return context.WithoutCancel(ctx)
	}
	for name, end := range map[string]func(context.Context) context.Context{"cancelled": cancelled, "past its deadline": expired} {
		t.Run(name, func(t *testing.T) {
			gate := &fakeGate{}
			broken := begin(t, WithGate(context.Background(), gate))
			broken.ctx = end(broken.ctx)
			broken.Fail(errors.New("connection reset"))
			broken.Finish()

			unread := begin(t, WithGate(context.Background(), gate))
			unread.ctx = end(unread.ctx)
			unread.Finish()

			for index, outcome := range gate.outcomes {
				if !outcome.Local {
					t.Errorf("outcome %d = %+v, want a local one", index, outcome)
				}
			}
		})
	}
}

func TestFailureBeforeTheCallerLeavesCounts(t *testing.T) {
	gate := &fakeGate{}
	ctx, leave := context.WithCancel(WithGate(context.Background(), gate))
	attempt := begin(t, ctx)
	failure := errors.New("connection reset")
	attempt.Fail(failure)
	leave()
	attempt.Finish()
	if want := (Outcome{Err: failure}); gate.outcomes[0] != want {
		t.Fatalf("outcome = %+v, want %+v", gate.outcomes[0], want)
	}
}

func TestFailuresOfTheProviderCount(t *testing.T) {
	gate := &fakeGate{}
	ctx, cancel := context.WithCancelCause(WithGate(context.Background(), gate))
	earlier := begin(t, ctx)
	earlier.Fail(errors.New("connection reset"))
	stalled := begin(t, ctx)
	cancel(ErrStreamIdleTimeout)
	stalled.Fail(context.Canceled)
	earlier.Finish()
	stalled.Finish()
	for index, outcome := range gate.outcomes {
		if outcome.Local {
			t.Errorf("outcome %d = %+v, want the provider's failure", index, outcome)
		}
	}
}

func TestAttemptsWithoutGateOrProvider(t *testing.T) {
	gate := &fakeGate{}
	for name, begin := range map[string]func() (*Attempt, error){
		"no gate":     func() (*Attempt, error) { return Begin(context.Background(), "acme") },
		"no provider": func() (*Attempt, error) { return Begin(WithGate(context.Background(), gate), "") },
	} {
		attempt, err := begin()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		attempt.Streaming()
		attempt.Finish()
	}
	if len(gate.calls) != 0 {
		t.Fatalf("a request to no particular provider reached the gate: %q", gate.calls)
	}

	var none *Attempt
	none.Responded(200)
	none.Streaming()
	none.Fail(errors.New("ignored"))
	none.Finish()
}

func TestAllowRetryAsksTheGate(t *testing.T) {
	if !AllowRetry(context.Background(), "acme") {
		t.Fatal("retries need no permission without a gate")
	}
	gate := &fakeGate{noRetries: true}
	if AllowRetry(WithGate(context.Background(), gate), "acme") {
		t.Fatal("the gate's refusal was ignored")
	}
}
