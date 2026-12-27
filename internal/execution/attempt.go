package execution

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Gate decides whether requests to a provider may start and learns how they
// end. It travels in the context of a gateway request, so every kind of outbound
// call passes the same circuits and limits without knowing who keeps them.
type Gate interface {
	// Admit asks for permission to send one request to provider. Model names the
	// model it is for, or is empty if it serves none, such as a file upload.
	Admit(provider, model string) (Admission, error)
	// AllowRetry reports whether the gateway may send one more request to repeat
	// a failed one. It bounds the load that retries add during an outage.
	AllowRetry(provider string) bool
}

// Admission is the permission to send one request. Finish must be called once.
type Admission interface {
	// Streaming reports that the provider has begun a response that can take
	// minutes to end. It proves that the provider works before Finish does.
	Streaming()
	Finish(Outcome)
}

// Outcome describes how one request to a provider ended.
type Outcome struct {
	Status  int           // HTTP status, or 0 if the provider sent none
	Latency time.Duration // until the response began
	Err     error         // nil if the response is complete and valid
	// Unreachable means that no connection to the provider could be made, which
	// does not depend on the model.
	Unreachable bool
	// Local means that the gateway or its caller ended the request, which says
	// nothing about the provider.
	Local bool
}

type gateKey struct{}
type modelKey struct{}

// WithGate makes the requests to providers that use ctx pass gate.
func WithGate(ctx context.Context, gate Gate) context.Context {
	return context.WithValue(ctx, gateKey{}, gate)
}

// WithModel names the model that requests using ctx are for, so that only this
// model answers for their failures. An empty model removes the name.
func WithModel(ctx context.Context, model string) context.Context {
	return context.WithValue(ctx, modelKey{}, model)
}

// AllowRetry asks the gate of ctx for one more request to provider.
func AllowRetry(ctx context.Context, provider string) bool {
	gate, _ := ctx.Value(gateKey{}).(Gate)
	return gate == nil || gate.AllowRetry(provider)
}

// Attempt is one request to a provider, from its admission to its end. Its
// methods may be called concurrently, and do nothing on a nil Attempt.
type Attempt struct {
	ctx       context.Context
	admission Admission
	calls     *Calls // nil if nobody follows them
	started   time.Time

	mu      sync.Mutex
	outcome Outcome
	ended   bool
}

// Begin admits a request to provider and spends one of the outbound attempts of
// ctx. Nothing may be sent if it fails. An empty provider names no particular
// one: the request only spends the attempt. The caller must call Finish.
func Begin(ctx context.Context, provider string) (*Attempt, error) {
	attempt := &Attempt{ctx: ctx, admission: openAdmission{}, started: time.Now()}
	model, _ := ctx.Value(modelKey{}).(string)
	if gate, _ := ctx.Value(gateKey{}).(Gate); gate != nil && provider != "" {
		admission, err := gate.Admit(provider, model)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrProviderAdmissionRejected, err)
		}
		attempt.admission = admission
	}
	if err := AcquireOutboundAttempt(ctx); err != nil {
		attempt.admission.Finish(Outcome{Err: err, Local: true})
		return nil, err
	}
	if calls, _ := ctx.Value(callsKey{}).(*Calls); calls != nil && provider != "" && model != "" {
		calls.begin()
		attempt.calls = calls
	}
	return attempt, nil
}

// Responded records the status of the provider's response and the time it took.
func (a *Attempt) Responded(status int) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.outcome.Status, a.outcome.Latency = status, time.Since(a.started)
}

// Streaming reports that a response has begun that can take minutes to end.
func (a *Attempt) Streaming() {
	if a != nil {
		a.admission.Streaming()
	}
}

// Fail records why the attempt failed. Only the first failure counts, and a nil
// error is none.
func (a *Attempt) Fail(err error) { a.fail(err, false) }

// FailUnreachable is Fail for an attempt that could not connect to the provider.
func (a *Attempt) FailUnreachable(err error) { a.fail(err, true) }

func (a *Attempt) fail(err error, unreachable bool) {
	if a == nil || err == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.outcome.Err == nil {
		a.outcome.Err, a.outcome.Unreachable, a.outcome.Local = err, unreachable, requestEnded(a.ctx)
	}
}

// Finish reports the outcome. Only the first call counts.
func (a *Attempt) Finish() {
	if a == nil {
		return
	}
	a.mu.Lock()
	outcome, ended := a.outcome, a.ended
	a.ended = true
	a.mu.Unlock()
	if ended {
		return
	}
	if outcome.Err == nil && requestEnded(a.ctx) {
		// The response may have been cut off without anybody noticing.
		outcome.Local = true
	}
	if a.calls != nil {
		a.calls.end(outcome)
	}
	a.admission.Finish(outcome)
}

// requestEnded reports whether the gateway request is over, by cancellation or
// by its deadline. Whatever fails from then on is not the provider's fault.
func requestEnded(ctx context.Context) bool {
	if ctx.Err() != nil {
		// An upload that the provider stopped reading was cancelled to end it.
		return !errors.Is(context.Cause(ctx), ErrStreamIdleTimeout)
	}
	return ScopeExpired(ctx)
}

type openAdmission struct{}

func (openAdmission) Streaming()     {}
func (openAdmission) Finish(Outcome) {}
