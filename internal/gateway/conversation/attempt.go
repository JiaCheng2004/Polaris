package conversation

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"go.opentelemetry.io/otel/attribute"
)

// nativeMethods call a provider that speaks the format of a surface itself.
type nativeMethods struct {
	complete func(ctx context.Context, payload json.RawMessage, model string) (*modality.NativeJSONResponse, error)
	stream   func(ctx context.Context, payload json.RawMessage, model string) (<-chan modality.NativeJSONStreamEvent, error)
}

// nativeFor returns the methods to send the request to a target in its original
// format, or nil if it has to be translated. Guardrails read the normalized form
// only, so a policy for the model rules the original format out.
func (t *turn) nativeFor(candidate target) *nativeMethods {
	if t.native == nil || t.guard.concerns(candidate.model) {
		return nil
	}
	return t.format.native(candidate.adapter)
}

// failure is an attempt that brought no answer.
type failure struct {
	answer *answer
	reason error
}

// failures collects the attempts that failed. Hedged ones run at the same time.
type failures struct {
	mu   sync.Mutex
	list []failure
}

func (f *failures) add(a *answer, reason error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = append(f.list, failure{a, reason})
}

// refusal returns the error with which the first target refused the request, or nil.
// It counts for all targets. What a fallback refuses, another one may accept.
func (f *failures) refusal() *failure {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, failed := range f.list {
		if failed.answer.index == 0 && !apierror.From(failed.reason).Class().Failover() {
			return &f.list[i]
		}
	}
	return nil
}

// decisive returns the failure that the caller has to know about. Nobody asked for a
// fallback, so what one of them lacks must not hide why it was needed.
func (f *failures) decisive() *failure {
	if refusal := f.refusal(); refusal != nil {
		return refusal
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, failed := range slices.Backward(f.list) {
		if apierror.From(failed.reason).Class().Failover() {
			return &f.list[i]
		}
	}
	return nil
}

// run asks one target after the other until one answers. If none does, it returns
// what an attempt has left behind, and its error.
func (t *turn) run(ctx context.Context) (*answer, error) {
	var hedge reliability.Hedge
	if !t.request.Stream && t.hedge.DelayMs > 0 {
		hedge = reliability.Hedge{Delay: time.Duration(t.hedge.DelayMs) * time.Millisecond, Extra: t.hedge.MaxExtra}
	}
	hedged := false
	var failed failures
	calls := make([]execution.Calls, len(t.targets))
	start := func(candidate int, after error) bool {
		name := t.targets[candidate].model.Provider
		if after == nil {
			started := execution.AllowRetry(ctx, name)
			hedged = hedged || started
			return started
		}
		if failed.refusal() != nil {
			return false
		}
		// Only a failure that may have added load at a provider needs credit from the
		// retry budget.
		return apierror.From(after).Class() != apierror.ClassTransient || execution.AllowRetry(ctx, name)
	}
	try := func(ctx context.Context, candidate int) (*answer, error) {
		a, err := t.attempt(ctx, candidate, &calls[candidate])
		if err != nil {
			failed.add(a, err)
		}
		return a, err
	}
	a, _, err := reliability.Race(ctx, len(t.targets), hedge, start, try)
	if err != nil && ctx.Err() == nil {
		if decisive := failed.decisive(); decisive != nil {
			a, err = decisive.answer, decisive.reason
		}
	}
	a.hedged = hedged
	a.others = execution.Unsent
	for i := range calls {
		if i != a.index {
			a.others = min(a.others, calls[i].Exposure())
		}
	}
	switch own := &calls[a.index]; {
	case err != nil:
		a.exposure = min(a.others, own.Exposure())
	case own.Lost():
		a.others = execution.Exposed
	}
	return a, err
}

// attempt asks one target and lets calls follow it. An error of the provider is in
// canonical form.
func (t *turn) attempt(ctx context.Context, index int, calls *execution.Calls) (*answer, error) {
	a := &answer{target: t.targets[index], index: index, id: t.answerID}
	ctx, span := obs.StartInternalSpan(ctx, "fallback.attempt",
		attribute.Int("polaris.fallback_attempt", index+1),
		attribute.String("polaris.provider", a.model.Provider),
		attribute.String("polaris.model", a.model.ID),
	)
	defer span.End()
	if index > 0 {
		span.SetAttributes(attribute.String("polaris.fallback_from", t.targets[0].model.ID))
	}

	request, err := t.guard.request(ctx, a.model)
	native := t.nativeFor(a.target)
	if err == nil && native == nil {
		request, err = t.files.deliver(ctx, t.snapshot, request, a.model)
	}
	if err == nil {
		a.metered = countsCover(request)
		err = t.dispatch(ctx)
	}
	if err != nil {
		if ctx.Err() != nil {
			err = endpoint.CallError(ctx, a.model.Provider, err)
		}
		obs.RecordSpanError(span, err)
		return a, err
	}

	start := time.Now()
	callCtx := calls.Follow(execution.WithModel(ctx, a.model.ID))
	if native != nil {
		err = t.callNative(callCtx, a, native)
	} else {
		err = t.call(callCtx, a, request)
	}
	a.latency = time.Since(start)
	if err != nil {
		reported := endpoint.CallError(ctx, a.model.Provider, err)
		obs.RecordSpanError(span, reported)
		t.countFailure(ctx, a.model, reported)
		return a, reported
	}
	return a, nil
}

// countFailure reports an error of a provider to the operator. When a fallback
// answers instead, nobody else notices that an account is out of order.
func (t *turn) countFailure(ctx context.Context, model provider.Model, reported *apierror.APIError) {
	if reported.Type == apierror.ClientDisconnected {
		return
	}
	t.metrics.IncProviderError(model.Provider, reported.Type)
	if reported.Class() == apierror.ClassAccount {
		slog.ErrorContext(ctx, "provider account cannot serve the request",
			"request_id", t.requestID, "provider", model.Provider, "model", model.ID,
			"error_code", reported.Code, "upstream", reported.Upstream)
	}
}

// call sends the normalized request.
func (t *turn) call(ctx context.Context, a *answer, request *modality.ChatRequest) error {
	outgoing := *request
	outgoing.Model, outgoing.Routing = a.model.ID, nil
	if !slices.Contains(a.model.Capabilities, modality.CapabilityReasoning) {
		outgoing.Reasoning = nil // which can only ask this model not to think
	}
	normal := normalizer{provider: a.model.Provider, model: a.model.ID, id: "chatcmpl-" + t.answerID}
	if !outgoing.Stream {
		response, err := a.adapter.Complete(ctx, &outgoing)
		if err != nil {
			return err
		}
		if response != nil {
			a.issuedID = response.ID
		}
		if err := normal.response(response); err != nil {
			return err
		}
		a.response, a.usage, a.final = response, response.Usage, true
		for _, choice := range response.Choices {
			a.finished(choice.FinishReason)
		}
		return nil
	}
	ctx, stop := context.WithCancel(ctx)
	events, err := a.adapter.Stream(ctx, &outgoing)
	if err == nil {
		a.chunks = &source[modality.ChatChunk]{provider: a.model.Provider, events: events, inspect: normal.chunk, last: normal.end}
		err = a.chunks.open(ctx)
	}
	if err != nil {
		stop()
		return err
	}
	a.stop = stop
	return nil
}

// callNative sends the request as the caller wrote it.
func (t *turn) callNative(ctx context.Context, a *answer, native *nativeMethods) error {
	if !t.request.Stream {
		response, err := native.complete(ctx, t.native, a.model.ID)
		if err != nil {
			return err
		}
		a.native, a.final = response, true
		if response.Usage != nil {
			a.usage = *response.Usage
		}
		return nil
	}
	ctx, stop := context.WithCancel(ctx)
	events, err := native.stream(ctx, t.native, a.model.ID)
	if err == nil {
		a.nativeEvents = &source[modality.NativeJSONStreamEvent]{provider: a.model.Provider, events: events, inspect: inspectNative(a.model.Provider)}
		err = a.nativeEvents.open(ctx)
	}
	if err != nil {
		stop()
		return err
	}
	a.stop = stop
	return nil
}
