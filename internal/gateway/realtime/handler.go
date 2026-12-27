// Package realtime serves sessions over WebSockets: spoken conversations, and the
// transcription of speech while it goes on.
//
// A session begins in two steps. Over HTTP a client says what it wants; the
// gateway chooses the model, reserves money for it and answers with a secret. With
// the secret the client opens the socket, once. The secret carries all that the
// gateway has to know then, so any replica can serve the socket; that the secret
// has been used is in the database.
//
//	protocol.go       in what the kinds of sessions differ
//	audio.go          conversations
//	transcription.go  transcription
//	secret.go         what the secret of a session stands for
//	socket.go         the connection to the client
//	relay.go          events in both directions, until the session ends
//	ledger.go         what a session may use, and what it costs
//	account.go        the durable records of a session and its budget
package realtime

import (
	"cmp"
	"context"
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/drain"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/gin-gonic/gin"
)

// Deps is what a Handler needs from the process.
type Deps struct {
	endpoint.Deps
	Sessions Sessions        // project authentication does not work without it
	Budgets  Budgets         // nor hard budgets without this
	Drainer  *drain.Registry // may be nil
}

// Handler serves the endpoints for sessions.
type Handler struct{ deps Deps }

// New returns a Handler.
func New(deps Deps) *Handler {
	if deps.Drainer == nil {
		deps.Drainer = drain.NewRegistry()
	}
	return &Handler{deps}
}

// CreateAudio prepares a spoken conversation.
func (h *Handler) CreateAudio(c *gin.Context) error { return create(h, &audio, c) }

// ConnectAudio is the socket of a spoken conversation.
func (h *Handler) ConnectAudio(c *gin.Context) error { return connect(h, &audio, c) }

// CreateTranscription prepares a transcription.
func (h *Handler) CreateTranscription(c *gin.Context) error { return create(h, &transcription, c) }

// ConnectTranscription is the socket of a transcription.
func (h *Handler) ConnectTranscription(c *gin.Context) error { return connect(h, &transcription, c) }

func create[Config, In, Out any](h *Handler, p *protocol[Config, In, Out], c *gin.Context) error {
	var cfg Config
	if err := endpoint.DecodeJSON(c, &cfg); err != nil {
		return err
	}
	snapshot, err := endpoint.Snapshot(c, h.deps.Runtime)
	if err != nil {
		return err
	}
	if err := p.complete(snapshot, &cfg); err != nil {
		return err
	}
	model, err := p.choose(c, h.deps.Deps, &cfg)
	if err != nil {
		return err
	}
	lifetime := cmp.Or(time.Duration(model.SessionTTL)*time.Second, config.DefaultRealtimeSessionTTL)
	if err := middleware.AdmitHardBudget(c, true, ceiling(model, lifetime, 1, p.responds)); err != nil {
		return err
	}

	granted := newGrant(middleware.GetAuthContext(c), model, lifetime, cfg)
	if hold, ok := middleware.CurrentHardBudgetHold(c); ok {
		granted.ReservationID, granted.ReservationNanos, granted.Estimated = hold.ReservationID, hold.AmountNanos, hold.Estimated()
	}
	expiresAt := time.Now().Add(lifetime).Truncate(time.Second)
	descriptor, err := p.issue(snapshot.Config, granted, expiresAt)
	if err != nil {
		return err
	}
	if granted.ofProject() {
		if err := h.register(c.Request.Context(), granted.durable(p.kind, expiresAt)); err != nil {
			return err
		}
	}
	middleware.DeferHardBudgetSettlement(c)
	c.JSON(http.StatusOK, descriptor)
	return nil
}

func connect[Config, In, Out any](h *Handler, p *protocol[Config, In, Out], c *gin.Context) error {
	snapshot, err := endpoint.Snapshot(c, h.deps.Runtime)
	if err != nil {
		return err
	}
	if err := checkUpgrade(c, h.deps.Runtime); err != nil {
		return err
	}
	id := c.Param("id")
	granted, expiresAt, err := p.open(snapshot.Config, id, c.GetHeader("Authorization"))
	if err != nil {
		return err
	}
	middleware.SetAuthContext(c, granted.caller())

	// The process does not stop before leave is called, that is, before everything
	// about the session is recorded.
	stop, leave := h.deps.Drainer.Join()
	defer leave()
	select {
	case <-stop:
		return &apierror.APIError{
			Status: http.StatusServiceUnavailable, Type: "overloaded", Code: "server_shutting_down",
			Message: "The server is shutting down. Connect again to reach another one.", RetryAfter: time.Second,
		}
	default:
	}

	ctx := c.Request.Context()
	var records *account
	if granted.ofProject() {
		if records, err = h.claim(ctx, granted.durable(p.kind, expiresAt)); err != nil {
			return err
		}
	}
	var books *ledger // once the session can cost something
	var client *socket
	defer func() { records.close(ctx, books, client != nil) }()

	registry, model, err := p.resume(snapshot, granted)
	if err != nil {
		return err
	}
	books = newLedger(model, snapshot.Pricing, granted.Lifetime, p.responds && granted.Estimated)
	if err := records.dispatch(ctx); err != nil {
		return err
	}
	outcome := middleware.RequestOutcome{
		Model: model.ID, Provider: model.Provider, Modality: model.Modality,
		Tier: model.PricingTier, Deployment: model.PricingDeployment,
		StatusCode: http.StatusInternalServerError, ErrorType: "internal_error", // if something panics
	}
	defer func() {
		books.report(&outcome)
		middleware.SetRequestOutcome(c, outcome)
	}()
	fail := func(failure *apierror.APIError) {
		outcome.StatusCode, outcome.ErrorType = failure.Status, failure.Type
		if failure.Status >= http.StatusInternalServerError {
			h.deps.Metrics.IncProviderError(model.Provider, failure.Type)
		}
	}

	// The provider gets more time than the client and the request, so that it can
	// still say what the last answer has used.
	providerCtx, hangUp := context.WithDeadline(execution.WithModel(context.WithoutCancel(ctx), model.ID), expiresAt.Add(2*lastAnswerWait))
	defer hangUp()
	upstream, err := p.connect(providerCtx, registry, model, granted.Config)
	if err != nil {
		failure := endpoint.CallError(ctx, model.Provider, err)
		fail(failure)
		return failure
	}
	defer func() { _ = upstream.Close() }()
	if client, err = accept(c); err != nil {
		failure := apierror.Disconnected(err)
		fail(failure)
		return failure
	}

	defer h.deps.Metrics.StartStream("realtime", string(model.Modality), model.Provider)()
	session := &relay[Config, In, Out]{protocol: p, snapshot: snapshot, socket: client, provider: upstream, ledger: books}
	if books.metered {
		session.pay = records.pay
	}
	sessionCtx, end := context.WithDeadline(ctx, expiresAt)
	defer end()
	if failure := session.run(sessionCtx, stop, p.describe(id, granted.Model, expiresAt)); failure != nil {
		fail(failure)
		_ = c.Error(failure) // for the access log: the client knows
		return nil
	}
	outcome.StatusCode, outcome.ErrorType = http.StatusSwitchingProtocols, ""
	return nil
}
