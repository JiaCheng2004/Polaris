// Package conversation serves the endpoints on which a model continues a
// conversation: the canonical interactions, and the Chat Completions, Responses
// and Messages formats that exist for compatibility.
//
// Each format is a surface. It decodes a request strictly into a
// modality.ChatRequest and renders the answer. What happens in between is the
// same for all of them, so that no format is a way around a policy:
//
//	targets.go    which models can serve the request, and in which order
//	guard.go      guardrails, for what goes to a provider and what comes back
//	semantic.go   the stored answer to a similar question
//	budget.go     the most that the request can cost
//	attempt.go    one target after the other, until one answers
//	source.go     a provider's stream, up to and after its first output
//	normalize.go  one form for the answers of all providers
package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/gateway/responsecache"
	"github.com/JiaCheng2004/Polaris/internal/guardrails"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/JiaCheng2004/Polaris/internal/routing"
	"github.com/JiaCheng2004/Polaris/internal/semcache"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/gin-gonic/gin"
)

// Deps is what a Handler needs from the process.
type Deps struct {
	endpoint.Deps
	Cache       cache.Cache          // keeps the answers of the semantic cache; may be nil
	Files       files.ResolverStore  // may be nil, which leaves out uploaded files
	Reliability *reliability.Manager // tells the router how the models fare; may be nil
}

// Handler serves the conversation endpoints.
type Handler struct {
	deps      Deps
	router    routing.Router
	policies  policyCompiler
	responses *responsecache.Cache
	semantic  *semcache.Cache
}

// New returns a Handler.
func New(deps Deps) *Handler {
	if deps.Reliability == nil {
		deps.Reliability = reliability.NewManager(reliability.Config{}, nil)
	}
	own := ownCalls{runtime: deps.Runtime}
	return &Handler{
		deps:      deps,
		policies:  policyCompiler{options: guardrails.Options{Judge: own, Metrics: deps.Metrics}},
		responses: responsecache.New(deps.Runtime, deps.Cache),
		semantic:  semcache.New(own, deps.Cache, deps.Metrics),
	}
}

// surface is a wire format in which a conversation is requested and answered.
type surface interface {
	// name identifies the format in metrics, logs and usage records.
	name() string
	// native returns what an adapter offers for providers that speak the format
	// themselves, or nil.
	native(adapter modality.ChatAdapter) *nativeMethods
	// render returns the document for a complete answer.
	render(a *answer) (any, error)
	// stream returns the writer for an answer that arrives in pieces.
	stream(a *answer, out *sink) streamWriter
}

// streamWriter writes normalized chunks in the format of a surface.
type streamWriter interface {
	begin() error
	chunk(modality.ChatChunk) error
	// end completes a stream of which all chunks have been written.
	end(modality.Usage) error
	// fail ends a stream that cannot be completed. It must also work for a native
	// stream, for which none of the others was called.
	fail(*apierror.APIError) error
}

// converse answers a request that a surface has read.
func (h *Handler) converse(c *gin.Context, format surface, in *parsed) error {
	responsecache.Bypass(c)
	if err := validate(in.request); err != nil {
		return err
	}
	t, err := h.begin(c, format, in)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	checked, err := t.inspect(ctx)
	t.introduce(c)
	if err != nil {
		middleware.SetRequestOutcome(c, failed(t.outcome(&answer{target: t.targets[0], exposure: execution.Unsent}), err))
		return err
	}
	similar := h.similar(c, t, checked)
	if similar.serve(c) {
		return nil
	}
	budget := conversationBudget(in, t.targets)
	if err := middleware.AdmitHardBudget(c, budget.Complete, budget.Estimates...); err != nil {
		return err
	}
	t.dispatch = middleware.HardBudgetDispatch(c)

	// For the reports, in case something panics from here on.
	middleware.SetRequestOutcome(c, failed(t.outcome(&answer{target: t.targets[0]}), nil))
	a, err := t.run(ctx)
	if err != nil {
		middleware.SetRequestOutcome(c, failed(t.outcome(a), err))
		return err
	}
	t.announce(c, a)
	switch {
	case in.request.Stream:
		t.relay(c, a)
		return nil
	case a.native != nil:
		middleware.SetRequestOutcome(c, t.outcome(a))
		c.Data(http.StatusOK, jsonContentType, a.native.Payload)
		return nil
	default:
		return t.respond(c, a, similar)
	}
}

const jsonContentType = "application/json; charset=utf-8"

// respond sends a complete answer.
func (t *turn) respond(c *gin.Context, a *answer, similar *similarQuestion) error {
	document, err := t.document(c.Request.Context(), a)
	if err != nil {
		middleware.SetRequestOutcome(c, failed(t.outcome(a), err))
		return err
	}
	middleware.SetRequestOutcome(c, t.outcome(a))
	if a.index == 0 && reusable(a.response) {
		similar.store(c, document)
	}
	c.Data(http.StatusOK, jsonContentType, document)
	return nil
}

// document applies the response guardrails to an answer and renders it.
func (t *turn) document(ctx context.Context, a *answer) (json.RawMessage, error) {
	if err := t.guard.response(ctx, a.model, a.response); err != nil {
		return nil, err
	}
	rendered, err := t.format.render(a)
	if err != nil {
		return nil, err
	}
	return json.Marshal(rendered)
}

// relay sends an answer while it arrives. The status is sent with the first event,
// so an error can only become the last one.
func (t *turn) relay(c *gin.Context, a *answer) {
	defer t.metrics.StartStream(t.format.name(), string(modality.ModalityChat), a.model.Provider)()
	defer a.stop()

	ctx := c.Request.Context()
	out := openSink(c)
	writer := t.format.stream(a, out)
	var err error
	if a.nativeEvents != nil {
		err = a.relayNative(ctx, out)
	} else {
		guard := t.guard.stream(ctx, a.model)
		defer guard.report()
		err = a.relayChunks(ctx, guard, writer, out)
	}

	outcome := t.outcome(a)
	defer func() { middleware.SetRequestOutcome(c, outcome) }()
	var unwritten *writeError
	switch {
	case err == nil:
	case errors.Is(ctx.Err(), context.Canceled):
		outcome.ErrorType = apierror.ClientDisconnected
	case errors.As(err, &unwritten):
		outcome.ErrorType = "stream_write_error"
	default:
		reported := endpoint.CallError(ctx, a.model.Provider, err)
		if reported.Class() != apierror.ClassFinal {
			t.metrics.IncProviderError(a.model.Provider, reported.Type)
		}
		outcome = failed(outcome, reported)
		_ = c.Error(reported)
		_ = writer.fail(reported)
	}
}
