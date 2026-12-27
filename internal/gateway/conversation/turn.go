package conversation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
)

// turn is one request on its way through the steps of this package. Attempts use
// it concurrently and can outlive the handler, so nothing in it changes once they
// run, and it does not hold the gin context.
type turn struct {
	format    surface
	request   *modality.ChatRequest // as the caller sent it
	native    json.RawMessage       // the same in the format of the surface, or nil
	requestID string
	answerID  string // of the answer and in the IDs of its items
	snapshot  *gwruntime.Snapshot
	metrics   *metrics.Recorder
	guard     *guard
	files     fileDelivery
	named     provider.Resolution // what the model name of the request stands for
	targets   []target            // at least one; a routing strategy can put another one than named first
	hedge     config.HedgeConfig
	dispatch  func(context.Context) error // must succeed before a provider is called
}

// answer is what a target returned. Exactly one of the four results is set once an
// attempt has succeeded.
type answer struct {
	target
	index    int                // of the target; more than 0 means a fallback
	hedged   bool               // attempts have overlapped
	others   execution.Exposure // what calls other than the answered one can have set off
	exposure execution.Exposure // the same for all attempts, if none has succeeded
	latency  time.Duration      // until the answer, or until a stream produced output
	id       string             // the end of its ID in every format
	issuedID string             // the one that the provider gave a complete answer, if any
	usage    modality.Usage
	final    bool     // the provider has finished, so the usage cannot grow any more
	metered  bool     // the usage says what the provider charges
	reasons  []string // why it finished

	response     *modality.ChatResponse
	chunks       *source[modality.ChatChunk]
	native       *modality.NativeJSONResponse
	nativeEvents *source[modality.NativeJSONStreamEvent]
	stop         context.CancelFunc // ends a stream
}

// begin finds out who can answer the request and under which policies.
func (h *Handler) begin(c *gin.Context, format surface, in *parsed) (*turn, error) {
	snapshot, err := endpoint.Snapshot(c, h.deps.Runtime)
	if err != nil {
		return nil, err
	}
	policies, err := h.policies.compile(snapshot.Config)
	if err != nil {
		return nil, err
	}
	chosen, err := h.plan(c, snapshot, format.name(), in.request)
	if err != nil {
		return nil, err
	}
	requestID := middleware.GetRequestID(c)
	t := &turn{
		format:    format,
		request:   in.request,
		native:    in.native,
		requestID: requestID,
		answerID:  newAnswerID(requestID),
		snapshot:  snapshot,
		metrics:   h.deps.Metrics,
		guard:     newGuard(policies, in.request, requestID),
		files:     fileDelivery{store: h.deps.Files, project: middleware.GetAuthContext(c).FileProject()},
		named:     chosen.resolution,
		targets:   chosen.targets,
		hedge:     chosen.hedge,
	}
	if in.nativeOnly != nil {
		t.targets = slices.DeleteFunc(t.targets, func(candidate target) bool { return t.nativeFor(candidate) == nil })
		if len(t.targets) == 0 {
			return nil, in.nativeOnly
		}
	}
	return t, nil
}

// newAnswerID returns an ID that contains the one of the request, so that an answer can
// be found in the logs. That one alone is not unique: a service may send all its calls
// with the X-Request-ID that it was called with itself, and the items of their answers
// meet in the input of the next call.
func newAnswerID(requestID string) string {
	var random [8]byte
	_, _ = rand.Read(random[:]) // crypto/rand.Read never returns an error.
	return requestID + "-" + hex.EncodeToString(random[:])
}

// inspect applies the request guardrails and returns the request for the first
// target. The policies for the model that the caller named decide whether the request
// is refused. A target that only its own policies forbid is left out instead.
func (t *turn) inspect(ctx context.Context) (*modality.ChatRequest, error) {
	if _, err := t.guard.request(ctx, t.named.Model); err != nil {
		return nil, err
	}
	for {
		checked, err := t.guard.request(ctx, t.targets[0].model)
		if err == nil || len(t.targets) == 1 {
			return checked, err
		}
		t.targets = t.targets[1:]
	}
}

// introduce tells the caller which model is asked first.
func (t *turn) introduce(c *gin.Context) {
	first := t.named
	first.Model = t.targets[0].model
	endpoint.WriteRoutingHeaders(c, first)
}

// announce tells the caller and the operator that a fallback has answered.
func (t *turn) announce(c *gin.Context, a *answer) {
	if a.index == 0 {
		return
	}
	first := t.targets[0].model
	c.Header("X-Polaris-Fallback", a.model.ID)
	c.Header("X-Polaris-Resolved-Model", a.model.ID)
	c.Header("X-Polaris-Resolved-Provider", a.model.Provider)
	t.metrics.IncFailover(t.format.name(), first.Provider, a.model.Provider)
	obs.AnnotateCurrentSpan(c.Request.Context(),
		attribute.String("polaris.fallback_from", first.ID),
		attribute.String("polaris.fallback_to", a.model.ID),
	)
}

// outcome describes an answer, or the last attempt at one, for metrics, logs,
// traces and billing.
func (t *turn) outcome(a *answer) middleware.RequestOutcome {
	outcome := middleware.RequestOutcome{
		Model:             a.model.ID,
		Provider:          a.model.Provider,
		Modality:          modality.ModalityChat,
		InterfaceFamily:   t.format.name(),
		StatusCode:        http.StatusOK,
		ProviderLatencyMs: int(a.latency.Milliseconds()),
		FinishReasons:     a.reasons,
		Hedged:            a.hedged,
		Exposure:          a.exposure,
	}
	// The usage of the others is unknown.
	outcome.SetUsage(a.usage, a.final && a.metered && a.others != execution.Exposed)
	if a.index > 0 {
		outcome.FallbackModel = a.model.ID
		outcome.FallbackProvider = t.targets[0].model.Provider
	}
	return outcome
}

// failed returns the outcome of a request that ended in err.
func failed(outcome middleware.RequestOutcome, err error) middleware.RequestOutcome {
	apiErr := apierror.From(err)
	outcome.StatusCode, outcome.ErrorType = apiErr.Status, apiErr.Type
	if apiErr.Code == guardrailBlocked {
		outcome.ErrorType = guardrailBlocked
	}
	return outcome
}

// finished notes why a choice ended.
func (a *answer) finished(reason string) {
	if reason != "" && !slices.Contains(a.reasons, reason) {
		a.reasons = append(a.reasons, reason)
	}
}

// relayChunks passes the chunks of a stream through the guardrails to the writer of
// the surface.
func (a *answer) relayChunks(ctx context.Context, guard *streamGuard, writer streamWriter, out *sink) error {
	if err := writer.begin(); err != nil {
		return err
	}
	err := a.chunks.relay(ctx, out, func(chunk modality.ChatChunk) error {
		if chunk.Usage != nil {
			a.usage = *chunk.Usage
		}
		for _, choice := range chunk.Choices {
			if choice.FinishReason != nil {
				a.finished(*choice.FinishReason)
			}
		}
		if err := guard.chunk(&chunk); err != nil {
			return err
		}
		return writer.chunk(chunk)
	})
	if err != nil {
		return err
	}
	a.final = true
	return writer.end(a.usage)
}

// relayNative passes the events of a provider on as they are.
func (a *answer) relayNative(ctx context.Context, out *sink) error {
	err := a.nativeEvents.relay(ctx, out, func(event modality.NativeJSONStreamEvent) error {
		if event.Usage != nil {
			a.usage = *event.Usage
		}
		return out.event(event.Event, event.Payload)
	})
	a.final = err == nil
	return err
}
