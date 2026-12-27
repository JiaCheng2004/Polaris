package middleware

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/gin-gonic/gin"
)

const (
	durableDispatchKey         = "polaris.idempotency.dispatch"
	durableStateKey            = "polaris.idempotency.state"
	idempotencyFinalizeTimeout = 5 * time.Second
	// idempotencyLeaseMargin covers what a handler and this middleware still
	// have to store after the request deadline.
	idempotencyLeaseMargin = 3 * idempotencyFinalizeTimeout
)

// DurableIdempotencyRepository is the middleware-owned transactional role.
// Its result write must survive caller cancellation once provider dispatch has
// crossed the non-idempotent boundary.
type DurableIdempotencyRepository interface {
	Claim(context.Context, durableidempotency.ClaimCommand) (durableidempotency.Claim, error)
	MarkDispatched(context.Context, durableidempotency.Claim) error
	Complete(context.Context, durableidempotency.Claim, durableidempotency.Result) error
	MarkIndeterminate(ctx context.Context, claim durableidempotency.Claim, code string) error
	Release(context.Context, durableidempotency.Claim) error
}

// Idempotency lets a submission with an Idempotency-Key header take effect once.
// A repeated key gets the stored response, and a different body for the same key
// is refused. Project mode requires the header and uses the durable repository;
// the evaluation modes pass requests without a key through.
func Idempotency(runtime *gwruntime.Holder, evaluation EvaluationIdempotencyStore, recorder *metrics.Recorder, endpoint string, durable DurableIdempotencyRepository) gin.HandlerFunc {
	keys := newKeyLocks()
	return func(c *gin.Context) {
		snapshot := RuntimeSnapshot(c, runtime)
		switch {
		case snapshot == nil || !snapshot.Config.Reliability.Idempotency.Enabled:
			c.Next()
		case snapshot.Config.Auth.Mode == config.AuthModeProject:
			durableIdempotency(c, snapshot.Config, durable, recorder, endpoint)
		case evaluation == nil:
			c.Next()
		default:
			evaluationIdempotency(c, snapshot.Config, evaluation, keys, recorder, endpoint)
		}
	}
}

// bufferRequestBody reads the whole body and puts it back for the handler.
func bufferRequestBody(c *gin.Context) ([]byte, bool) {
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var known *apierror.APIError
		if !errors.As(err, &known) {
			known = apierror.InvalidRequest("invalid_body", "", "Request body could not be read.")
		}
		httputil.WriteError(c, known)
		return nil, false
	}
	_ = c.Request.Body.Close()
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
	return raw, true
}

func idempotencyRetention(cfg *config.Config) time.Duration {
	if cfg.Reliability.Idempotency.TTL > 0 {
		return cfg.Reliability.Idempotency.TTL
	}
	return 24 * time.Hour
}

func writeIdempotencyConflict(c *gin.Context) {
	httputil.WriteError(c, apierror.NewError(http.StatusConflict, "conflict_error", "idempotency_key_reuse", "Idempotency-Key", "This Idempotency-Key was already used with a different request body."))
}

func writeIdempotencyInProgress(c *gin.Context) {
	httputil.WriteError(c, &apierror.APIError{
		Status: http.StatusConflict, Type: "conflict_error", Code: "idempotency_in_progress", Param: "Idempotency-Key",
		Message: "A request with this Idempotency-Key is still in progress.", RetryAfter: time.Second,
	})
}

func writeIdempotencyUnavailable(c *gin.Context, endpoint string, err error) {
	slog.ErrorContext(c.Request.Context(), "idempotency key could not be checked", "endpoint", endpoint, "project_id", GetAuthContext(c).ProjectID, "error", err)
	httputil.WriteError(c, apierror.NewError(http.StatusServiceUnavailable, "internal_error", "idempotency_authority_unavailable", "", "Durable idempotency is unavailable."))
}

type dispatchMarker struct {
	once       sync.Once
	dispatched atomic.Bool
	err        error
	mark       func() error
}

type durableRequestState struct {
	claim     durableidempotency.Claim
	config    *config.Config
	completed atomic.Bool
}

func (marker *dispatchMarker) Mark() error {
	if marker == nil {
		return nil
	}
	marker.once.Do(func() {
		marker.err = marker.mark()
		if marker.err == nil {
			marker.dispatched.Store(true)
		}
	})
	return marker.err
}

// MarkIdempotencyDispatched must be called immediately before the first
// non-idempotent provider operation. It is a no-op on routes without durable
// idempotency, which keeps provider handlers independent from deployment mode.
func MarkIdempotencyDispatched(c *gin.Context) error {
	if c == nil {
		return nil
	}
	value, ok := c.Get(durableDispatchKey)
	if !ok {
		return nil
	}
	marker, _ := value.(*dispatchMarker)
	return marker.Mark()
}

func durableIdempotency(c *gin.Context, cfg *config.Config, repository DurableIdempotencyRepository, recorder *metrics.Recorder, endpoint string) {
	if repository == nil {
		writeIdempotencyUnavailable(c, endpoint, errors.New("no durable idempotency repository is configured"))
		return
	}
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if key == "" {
		httputil.WriteError(c, apierror.InvalidRequest("idempotency_key_required", "Idempotency-Key", "This operation requires an Idempotency-Key header."))
		return
	}
	if len(key) > 255 {
		httputil.WriteError(c, apierror.InvalidRequest("invalid_idempotency_key", "Idempotency-Key", "Idempotency-Key must not exceed 255 bytes."))
		return
	}
	raw, ok := bufferRequestBody(c)
	if !ok {
		return
	}
	retention := idempotencyRetention(cfg)
	// A caller who leaves during the statement must not leave the key taken.
	claimContext, cancel := idempotencyFinalizeContext(c.Request.Context())
	defer cancel()
	claim, err := repository.Claim(claimContext, durableidempotency.ClaimCommand{
		RecordID:  uuid.New().String(),
		ProjectID: GetAuthContext(c).ProjectID,
		Operation: endpoint,
		Key:       key,
		InputHash: durableidempotency.HashInput(raw),
		// A retry that finds an expired lease gives the first request up, so the
		// lease has to last as long as that request may run.
		LeaseDuration: cfg.Reliability.AttemptBudget.RequestDeadline + idempotencyLeaseMargin,
		Retention:     retention,
	})
	if errors.Is(err, durableidempotency.ErrInputConflict) {
		writeIdempotencyConflict(c)
		return
	}
	if err != nil {
		writeIdempotencyUnavailable(c, endpoint, err)
		return
	}
	if claim.Outcome != durableidempotency.OutcomeAcquired {
		answerObservedClaim(c, cfg, claim, recorder, endpoint)
		return
	}
	runWithDurableClaim(c, cfg, repository, claim)
}

// answerObservedClaim answers a request whose key belongs to an earlier one.
func answerObservedClaim(c *gin.Context, cfg *config.Config, claim durableidempotency.Claim, recorder *metrics.Recorder, endpoint string) {
	switch {
	case claim.Outcome == durableidempotency.OutcomeReplay && claim.Record.Result != nil:
		result, err := openDurableResult(cfg, claim, *claim.Record.Result)
		if err != nil {
			httputil.WriteError(c, apierror.NewError(http.StatusServiceUnavailable, "internal_error", "idempotency_replay_unavailable", "", "The protected idempotency response cannot be replayed with the configured key set."))
			return
		}
		replayDurableResult(c, result)
		recorder.IncIdempotentReplay(endpoint)
	case claim.Outcome == durableidempotency.OutcomeInProgress:
		writeIdempotencyInProgress(c)
	case claim.Outcome == durableidempotency.OutcomeIndeterminate:
		httputil.WriteError(c, apierror.NewError(http.StatusConflict, "conflict_error", "idempotency_indeterminate", "Idempotency-Key", "The prior request may have reached the provider; automatic replay is unsafe."))
	default:
		httputil.WriteError(c, apierror.NewError(http.StatusServiceUnavailable, "internal_error", "idempotency_record_invalid", "", "The idempotency record is invalid."))
	}
}

func runWithDurableClaim(c *gin.Context, cfg *config.Config, repository DurableIdempotencyRepository, claim durableidempotency.Claim) {
	state := &durableRequestState{claim: claim, config: cfg}
	c.Set(durableStateKey, state)
	marker := &dispatchMarker{mark: func() error {
		return repository.MarkDispatched(c.Request.Context(), claim)
	}}
	c.Set(durableDispatchKey, marker)
	capture := &idemCapture{ResponseWriter: c.Writer}
	c.Writer = capture
	callerContext := c.Request.Context()

	returned := false
	defer func() {
		// This also runs when the handler panicked.
		if state.completed.Load() {
			return
		}
		complete := returned && capture.answered()
		outcome, _ := GetRequestOutcome(c)
		dispatched := marker.dispatched.Load() && outcome.Exposure == execution.Exposed
		verdict := judgeResponse(capture.Status(), complete, dispatched, callerContext.Err() != nil)
		if err := finishDurableClaim(callerContext, repository, claim, verdict, capture); err != nil {
			slog.ErrorContext(callerContext, "idempotency key could not be finished",
				"endpoint", claim.Record.Operation, "project_id", claim.Record.ProjectID, "record_id", claim.Record.ID, "error", err)
		}
	}()
	c.Next()
	returned = true
}

// idemCapture keeps a copy of the response, so that it can be stored.
// The status is read back from gin's ResponseWriter.Status() after the handler
// runs (gin's WriteHeaderNow bypasses a wrapper's WriteHeader).
type idemCapture struct {
	gin.ResponseWriter
	body bytes.Buffer
}

func (w *idemCapture) Write(b []byte) (int, error) {
	w.body.Write(b)
	return w.ResponseWriter.Write(b)
}

func (w *idemCapture) WriteString(s string) (int, error) {
	w.body.WriteString(s)
	return w.ResponseWriter.WriteString(s)
}

// answered reports whether the handler produced a response. Gin reports status
// 200 for a handler that returned without one, for example because the caller
// was gone.
func (w *idemCapture) answered() bool {
	return w.Written() || w.Status() != http.StatusOK
}

// keyVerdict is what a key answers after the request that owned it.
type keyVerdict int

const (
	keyIsFree keyVerdict = iota
	keyIsIndeterminate
	keyReplaysResponse
)

// judgeResponse decides what a key answers from now on. As long as no provider can
// have begun to work, a refusal such as an empty budget is temporary, and a retry
// is harmless. Afterwards a retry could pay twice. The response is then kept even
// if the caller has gone, because it may be the only record of an accepted job.
func judgeResponse(status int, complete, dispatched, callerGone bool) keyVerdict {
	if !dispatched && (!complete || callerGone || status >= http.StatusBadRequest) {
		return keyIsFree
	}
	if !complete || status >= http.StatusInternalServerError {
		return keyIsIndeterminate
	}
	return keyReplaysResponse
}

func finishDurableClaim(ctx context.Context, repository DurableIdempotencyRepository, claim durableidempotency.Claim, verdict keyVerdict, response *idemCapture) error {
	ctx, cancel := idempotencyFinalizeContext(ctx)
	defer cancel()
	switch verdict {
	case keyIsFree:
		return repository.Release(ctx, claim)
	case keyIsIndeterminate:
		return repository.MarkIndeterminate(ctx, claim, "handler_failed_after_dispatch")
	}
	headers, err := json.Marshal(replayableResponseHeaders(response.Header()))
	if err == nil {
		err = repository.Complete(ctx, claim, durableidempotency.Result{Status: response.Status(), Headers: headers, Body: response.body.Bytes()})
	}
	if err == nil {
		return nil
	}
	return errors.Join(err, repository.MarkIndeterminate(ctx, claim, "response_persistence_failed"))
}

func idempotencyFinalizeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), idempotencyFinalizeTimeout)
}

func replayableResponseHeaders(headers http.Header) map[string]string {
	result := map[string]string{}
	for _, name := range []string{"Content-Type", "Cache-Control", "Pragma", "X-Polaris-Resolved-Model", "X-Polaris-Resolved-Provider"} {
		if value := headers.Get(name); value != "" {
			result[name] = value
		}
	}
	return result
}

// PrepareDurableIdempotencyCompletion builds a replay result that a durable
// repository can commit in the same transaction as a control-plane mutation.
// Sensitive bodies are sealed before they leave the handler layer.
func PrepareDurableIdempotencyCompletion(
	c *gin.Context,
	status int,
	headers http.Header,
	body []byte,
	sensitive bool,
) (durableidempotency.Completion, error) {
	if c == nil {
		return durableidempotency.Completion{}, errors.New("idempotency request context is required")
	}
	value, ok := c.Get(durableStateKey)
	if !ok {
		return durableidempotency.Completion{}, errors.New("durable idempotency claim is missing")
	}
	state, ok := value.(*durableRequestState)
	if !ok || state == nil || state.config == nil {
		return durableidempotency.Completion{}, errors.New("durable idempotency state is invalid")
	}
	replayHeaders, err := json.Marshal(replayableResponseHeaders(headers))
	if err != nil {
		return durableidempotency.Completion{}, fmt.Errorf("encode idempotency response headers: %w", err)
	}
	result := durableidempotency.Result{Status: status, Headers: replayHeaders, Body: bytes.Clone(body)}
	if sensitive {
		peppers, pepperErr := projectPepperSet(state.config)
		if pepperErr != nil {
			return durableidempotency.Completion{}, pepperErr
		}
		defer identity.ClearPepperSet(&peppers)
		result, err = durableidempotency.ProtectResult(rand.Reader, peppers, state.claim, result)
		if err != nil {
			return durableidempotency.Completion{}, fmt.Errorf("protect idempotency response: %w", err)
		}
	}
	return durableidempotency.Completion{Claim: state.claim, Result: result}, nil
}

// MarkDurableIdempotencyCompleted tells the outer middleware that the
// resource repository committed the replay result atomically.
func MarkDurableIdempotencyCompleted(c *gin.Context) {
	if c == nil {
		return
	}
	value, ok := c.Get(durableStateKey)
	if !ok {
		return
	}
	if state, ok := value.(*durableRequestState); ok && state != nil {
		state.completed.Store(true)
	}
}

func openDurableResult(cfg *config.Config, claim durableidempotency.Claim, result durableidempotency.Result) (durableidempotency.Result, error) {
	if result.BodyEncoding == "" {
		return result, nil
	}
	peppers, err := projectPepperSet(cfg)
	if err != nil {
		return durableidempotency.Result{}, err
	}
	defer identity.ClearPepperSet(&peppers)
	return durableidempotency.OpenResult(peppers, claim, result)
}

func projectPepperSet(cfg *config.Config) (identity.PepperSet, error) {
	return identity.NewPepperSet(cfg.Auth.APIKeys.ActivePepperID, cfg.Auth.APIKeys.Peppers)
}

func replayDurableResult(c *gin.Context, result durableidempotency.Result) {
	var headers map[string]string
	_ = json.Unmarshal(result.Headers, &headers)
	for name, value := range headers {
		c.Header(name, value)
	}
	c.Header("Idempotency-Replayed", "true")
	contentType := c.Writer.Header().Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	c.Data(result.Status, contentType, result.Body)
	// Without this, gin would run the handler and submit the job a second time.
	c.Abort()
}
