package middleware

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	durablebudget "github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

type recordingHardBudgetRepository struct {
	reserveCommands []durablebudget.ReserveCommand
	settledNanos    []int64
	settleErr       error
	released        int
	releaseErr      error
	dispatched      int
	finalizeCtxErr  error
	reserveErr      error
	dispatchErr     error
	limited         bool
	limitedErr      error
}

func (repository *recordingHardBudgetRepository) HasActivePolicy(context.Context, string, string) (bool, error) {
	return repository.limited, repository.limitedErr
}

func (repository *recordingHardBudgetRepository) MarkDispatched(ctx context.Context, _, _ string) (durablebudget.Reservation, error) {
	repository.dispatched++
	return durablebudget.Reservation{ID: "reservation-id"}, cmp.Or(ctx.Err(), repository.dispatchErr)
}

func (repository *recordingHardBudgetRepository) Reserve(ctx context.Context, command durablebudget.ReserveCommand) (durablebudget.Reservation, error) {
	repository.reserveCommands = append(repository.reserveCommands, command)
	if err := cmp.Or(ctx.Err(), repository.reserveErr); err != nil {
		return durablebudget.Reservation{}, err
	}
	return durablebudget.Reservation{ID: "reservation-id", RequestedNanos: command.AmountNanos}, nil
}

func (repository *recordingHardBudgetRepository) Settle(ctx context.Context, _, _ string, actualNanos int64) (durablebudget.Reservation, error) {
	repository.finalizeCtxErr = ctx.Err()
	repository.settledNanos = append(repository.settledNanos, actualNanos)
	return durablebudget.Reservation{}, repository.settleErr
}

func (repository *recordingHardBudgetRepository) Release(ctx context.Context, _, _ string) (durablebudget.Reservation, error) {
	repository.finalizeCtxErr = ctx.Err()
	repository.released++
	return durablebudget.Reservation{}, repository.releaseErr
}

// serveBudgeted sends one POST request through the budget middleware.
func serveBudgeted(ctx context.Context, cfg config.Config, path string, repository HardBudgetRepository, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	return serveBudgetedWatched(ctx, cfg, path, repository, watchers{logger: discardLog()}, handler)
}

// watchers are what tells the operator about the budgets.
type watchers struct {
	logger  *slog.Logger
	metrics *metrics.Recorder
	audit   *store.AsyncAuditLogger
}

func serveBudgetedWatched(ctx context.Context, cfg config.Config, path string, repository HardBudgetRepository, watched watchers, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	cfg.Auth.Mode = config.AuthModeProject
	holder := gwruntime.NewHolder(&cfg, nil)
	engine := gin.New()
	engine.Use(
		gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) { c.AbortWithStatus(http.StatusInternalServerError) }),
		func(c *gin.Context) {
			SetRuntimeSnapshot(c, holder.Current())
			SetAuthContext(c, AuthContext{OrganizationID: "organization", ProjectID: "project", KeyID: "key"})
			SetRequestID(c, "request")
		},
		Budget(holder, nil, watched.metrics, watched.audit, watched.logger, repository),
	)
	engine.POST(path, handler)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, nil).WithContext(ctx))
	return response
}

// provider admits the request, calls the provider, and reports its outcome.
func provider(outcome *RequestOutcome, complete bool, estimates ...pricing.EstimateRequest) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := AdmitHardBudget(c, complete, estimates...); err != nil {
			httputil.WriteError(c, err)
			return
		}
		if err := MarkHardBudgetDispatched(c); err != nil {
			httputil.WriteError(c, err)
			return
		}
		if outcome != nil {
			SetRequestOutcome(c, *outcome)
		}
		c.Status(http.StatusNoContent)
	}
}

func TestHardBudgetAdmissionUsesResolvedRequestEstimate(t *testing.T) {
	repository := &recordingHardBudgetRepository{}
	estimate := pricing.EstimateRequest{Model: "openai/gpt-6.2-sol", InputTokens: 10_000, OutputTokens: 2_000, ReasoningTokens: 2_000}
	actual := pricing.EstimateRequest{Model: "openai/gpt-6.2-sol", InputTokens: 100, OutputTokens: 50}
	ctx, cancel := context.WithCancel(context.Background())
	call := provider(&RequestOutcome{
		Model: "openai/gpt-6.2-sol", PromptTokens: actual.InputTokens, CompletionTokens: actual.OutputTokens, UsageComplete: true,
	}, true, estimate)

	response := serveBudgeted(ctx, config.Default(), "/v1/chat/completions", repository, func(c *gin.Context) {
		call(c)
		cancel()
	})
	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
	if len(repository.reserveCommands) != 1 {
		t.Fatalf("reserve calls = %d, want 1", len(repository.reserveCommands))
	}
	wantReservation := pricing.Default().Estimate(estimate).TotalNanos
	if got := repository.reserveCommands[0].AmountNanos; got != wantReservation {
		t.Fatalf("reservation = %d, want request estimate %d", got, wantReservation)
	}
	if want := []int64{pricing.Default().Estimate(actual).TotalNanos}; !slices.Equal(repository.settledNanos, want) {
		t.Fatalf("settled = %v, want %v", repository.settledNanos, want)
	}
	if repository.finalizeCtxErr != nil {
		t.Fatalf("detached finalization context error = %v", repository.finalizeCtxErr)
	}
}

// The cost of a request is what its usage costs, whether its reservation was computed
// or configured. Only if the cost is not known, the reservation stands in for it.
func TestHardBudgetChargesWhatARequestCosts(t *testing.T) {
	cfg := config.Default()
	cfg.ControlPlane.Admission.DefaultReservationNanos = 10_000_000
	unpriced := RequestOutcome{Model: "openai/gpt-6.2-sol", PromptTokens: 100, Characters: 5, UsageComplete: true}
	usage := RequestOutcome{Model: "openai/gpt-6.2-sol", PromptTokens: 100, CompletionTokens: 50, UsageComplete: true}
	cost := pricing.Default().Estimate(billableUsage(usage)).TotalNanos
	if cost <= 0 || cost >= 10_000_000 {
		t.Fatalf("the example costs %d", cost)
	}
	excessive := usage
	excessive.CompletionTokens = 1_000_000
	much := pricing.Default().Estimate(billableUsage(excessive)).TotalNanos
	incomplete, excessiveAndIncomplete := usage, excessive
	incomplete.UsageComplete, excessiveAndIncomplete.UsageComplete = false, false
	free := RequestOutcome{Model: "ollama/gemma4", PromptTokens: 100, UsageComplete: true}

	for name, test := range map[string]struct {
		outcome RequestOutcome
		settled int64
		events  []string // that the operator hears about
	}{
		"known":                      {usage, cost, nil},
		"free":                       {free, 0, nil},
		"more than was reserved":     {excessive, much, []string{"budget.reservation_exceeded"}},
		"perhaps more than reported": {incomplete, 10_000_000, []string{"budget.reservation_consumed"}},
		"surely more than reserved":  {excessiveAndIncomplete, much, []string{"budget.reservation_consumed", "budget.reservation_exceeded"}},
		"no price for a part":        {unpriced, 10_000_000, []string{"budget.reservation_consumed"}},
		"unknown model":              {RequestOutcome{Model: "own/model", PromptTokens: 1, UsageComplete: true}, 10_000_000, []string{"budget.reservation_consumed"}},
		"no usage":                   {RequestOutcome{Model: "openai/gpt-6.2-sol", TotalTokens: 5, UsageComplete: true}, 10_000_000, []string{"budget.reservation_consumed"}},
		"nothing":                    {RequestOutcome{}, 10_000_000, []string{"budget.reservation_consumed"}},
	} {
		for _, settleErr := range []error{nil, errors.New("database down")} {
			var log bytes.Buffer
			repository, trail := &recordingHardBudgetRepository{settleErr: settleErr}, &auditTrail{}
			audit := store.NewAsyncAuditLogger(trail, discardLog(), store.LoggerConfig{})
			serveBudgetedWatched(context.Background(), cfg, "/v1/chat/completions", repository,
				watchers{logger: slog.New(slog.NewTextHandler(&log, nil)), audit: audit}, provider(&test.outcome, false))
			if !slices.Equal(repository.settledNanos, []int64{test.settled}) {
				t.Errorf("%s: settled %v, want %d", name, repository.settledNanos, test.settled)
			}
			if got := strings.Count(log.String(), "level=WARN"); got != len(test.events) {
				t.Errorf("%s: %d warnings, want %d:\n%s", name, got, len(test.events), &log)
			}
			events := test.events
			if settleErr != nil {
				events = append(slices.Clone(events), "budget.settlement_failed")
			}
			trail.want(t, name, audit, events...)
			if got, want := strings.Contains(log.String(), "level=ERROR"), settleErr != nil; got != want {
				t.Errorf("%s: an error in the log is %t, want %t:\n%s", name, got, want, &log)
			}
		}
	}
}

// Nobody has to look into an answer that its caller has stopped.
func TestHardBudgetOfAStoppedAnswer(t *testing.T) {
	stopped, stop := context.WithCancel(t.Context())
	defer stop()
	late, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	for name, test := range map[string]struct {
		ctx   context.Context
		level string
	}{"stopped by the caller": {stopped, "level=INFO"}, "stopped by the deadline": {late, "level=WARN"}} {
		var log bytes.Buffer
		repository, trail := &recordingHardBudgetRepository{}, &auditTrail{}
		audit := store.NewAsyncAuditLogger(trail, discardLog(), store.LoggerConfig{})
		call := provider(&RequestOutcome{Model: "openai/gpt-6.2-sol"}, false)
		serveBudgetedWatched(test.ctx, config.Default(), "/v1/chat/completions", repository,
			watchers{logger: slog.New(slog.NewTextHandler(&log, nil)), audit: audit}, func(c *gin.Context) {
				call(c)
				stop()
			})
		if len(repository.settledNanos) != 1 || repository.settledNanos[0] == 0 {
			t.Errorf("%s: settled %v", name, repository.settledNanos)
		}
		if strings.Count(log.String(), "level=") != 1 || !strings.Contains(log.String(), test.level) {
			t.Errorf("%s: want one line with %s:\n%s", name, test.level, &log)
		}
		trail.want(t, name, audit, "budget.reservation_consumed")
	}
}

// auditTrail keeps the events that the middleware reports.
type auditTrail struct{ events []store.AuditEvent }

func (a *auditTrail) LogAuditEventBatch(_ context.Context, events []store.AuditEvent) error {
	a.events = append(a.events, events...)
	return nil
}

// want checks the kinds of all events, and that they name who caused them.
func (a *auditTrail) want(t *testing.T, name string, audit *store.AsyncAuditLogger, kinds ...string) {
	t.Helper()
	if err := audit.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, event := range a.events {
		got = append(got, event.Kind)
		if event.OrganizationID != "organization" || event.ProjectID != "project" || event.ActorKeyID != "key" || event.RequestID != "request" || !strings.HasPrefix(event.MetadataJSON, `{"`) {
			t.Errorf("%s: event = %+v", name, event)
		}
	}
	if !slices.Equal(got, kinds) {
		t.Errorf("%s: events = %q, want %q", name, got, kinds)
	}
}

func TestHardBudgetReportsARefusal(t *testing.T) {
	recorder, trail := metrics.NewRecorder(), &auditTrail{}
	audit := store.NewAsyncAuditLogger(trail, discardLog(), store.LoggerConfig{})
	repository := &recordingHardBudgetRepository{reserveErr: durablebudget.ErrBudgetExceeded}
	response := serveBudgetedWatched(context.Background(), config.Default(), "/v1/embeddings", repository,
		watchers{logger: discardLog(), metrics: recorder, audit: audit}, provider(nil, false))
	assertErrorCode(t, response, http.StatusTooManyRequests, "budget_exceeded")
	trail.want(t, "a refusal", audit, "budget.denied")
	scrape := httptest.NewRecorder()
	recorder.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `polaris_budget_denials_total{operation="embeddings"} 1`; !strings.Contains(scrape.Body.String(), want) {
		t.Errorf("the metrics lack %s", want)
	}
}

func TestHardBudgetChargesNothingThatNoProviderCanCharge(t *testing.T) {
	estimate := pricing.EstimateRequest{Model: "openai/gpt-6.2-sol", InputTokens: 1_000, OutputTokens: 1_000}
	whole := pricing.Default().Estimate(estimate).TotalNanos
	for name, test := range map[string]struct {
		outcome *RequestOutcome
		want    int64
	}{
		"never sent":     {&RequestOutcome{Model: estimate.Model, StatusCode: 503, Exposure: execution.Unsent}, 0},
		"refused":        {&RequestOutcome{Model: estimate.Model, StatusCode: 502, Exposure: execution.Refused}, 0},
		"unknown":        {&RequestOutcome{Model: estimate.Model, StatusCode: 502, Exposure: execution.Exposed}, whole},
		"nobody said so": {nil, whole},
	} {
		repository := &recordingHardBudgetRepository{}
		serveBudgeted(context.Background(), config.Default(), "/v1/chat/completions", repository, provider(test.outcome, true, estimate))
		if !slices.Equal(repository.settledNanos, []int64{test.want}) {
			t.Errorf("%s: settled = %v, want %d", name, repository.settledNanos, test.want)
		}
	}
}

func TestHardBudgetReservesNothingForFreeModels(t *testing.T) {
	free := pricing.EstimateRequest{Model: "ollama/gemma4", InputTokens: 1_000}
	cfg := config.Default()
	cfg.ControlPlane.Admission.DefaultReservationNanos = 0
	repository := &recordingHardBudgetRepository{limited: true}
	response := serveBudgeted(context.Background(), cfg, "/v1/embeddings", repository, provider(nil, true, free))
	if response.Code != http.StatusNoContent || len(repository.reserveCommands) != 0 || repository.dispatched != 0 || len(repository.settledNanos) != 0 {
		t.Fatalf("status = %d, repository = %+v", response.Code, repository)
	}

	priced := pricing.EstimateRequest{Model: "openai/gpt-6.2-sol", InputTokens: 1_000}
	serveBudgeted(context.Background(), cfg, "/v1/embeddings", repository, provider(nil, true, free, priced))
	if len(repository.reserveCommands) != 1 || repository.reserveCommands[0].AmountNanos != pricing.Default().Estimate(priced).TotalNanos {
		t.Fatalf("reserve commands = %+v for a free model and a priced one", repository.reserveCommands)
	}
}

// Sessions charge what they really use only if their hold was computed from prices.
func TestHardBudgetHoldTellsEstimatesFromConfiguredAmounts(t *testing.T) {
	for name, test := range map[string]struct {
		complete bool
		model    string
		want     bool
	}{
		"priced":         {true, "openai/gpt-6.2-sol", true},
		"unknown price":  {true, "own/model", false},
		"cost not known": {false, "openai/gpt-6.2-sol", false},
	} {
		t.Run(name, func(t *testing.T) {
			serveBudgeted(context.Background(), config.Default(), "/v1/realtime/sessions", &recordingHardBudgetRepository{}, func(c *gin.Context) {
				if err := AdmitHardBudget(c, test.complete, pricing.EstimateRequest{Model: test.model, InputTokens: 1_000}); err != nil {
					t.Fatal(err)
				}
				if hold, held := CurrentHardBudgetHold(c); !held || hold.Estimated() != test.want {
					t.Errorf("hold = %+v (%t), want estimated = %t", hold, held, test.want)
				}
			})
		})
	}
}

func TestHardBudgetReleasesWorkThatWasNotDispatched(t *testing.T) {
	for name, afterAdmission := range map[string]gin.HandlerFunc{
		"refused":  func(c *gin.Context) { c.Status(http.StatusBadRequest) },
		"panicked": func(*gin.Context) { panic("handler bug") },
	} {
		repository := &recordingHardBudgetRepository{}
		serveBudgeted(context.Background(), config.Default(), "/v1/images/generations", repository, func(c *gin.Context) {
			if err := AdmitHardBudget(c, false); err != nil {
				t.Errorf("%s: AdmitHardBudget() error = %v", name, err)
			}
			afterAdmission(c)
		})
		if len(repository.reserveCommands) != 1 || repository.released != 1 || len(repository.settledNanos) != 0 {
			t.Errorf("%s: reserve/release/settle = %d/%d/%v, want 1/1/none", name,
				len(repository.reserveCommands), repository.released, repository.settledNanos)
		}
	}
}

// When a caller leaves during a statement, it has to end all the same. If its answer is lost
// for another reason, the request must not be charged for a provider that nobody called.
func TestHardBudgetKnowsWhatItsStatementsHaveDone(t *testing.T) {
	estimate := pricing.EstimateRequest{Model: "openai/gpt-6.2-sol", InputTokens: 1000, OutputTokens: 1000}
	usage := &RequestOutcome{Model: estimate.Model, PromptTokens: 1, CompletionTokens: 1, UsageComplete: true}
	gone, leave := context.WithCancel(context.Background())
	leave()
	left := &recordingHardBudgetRepository{}
	if response := serveBudgeted(gone, config.Default(), "/v1/messages", left, provider(usage, true, estimate)); response.Code != http.StatusNoContent {
		t.Errorf("caller who has left: %d %s", response.Code, response.Body)
	}
	if len(left.settledNanos) != 1 || left.released != 0 {
		t.Errorf("caller who has left: settled %v, released %d times", left.settledNanos, left.released)
	}

	lost := &recordingHardBudgetRepository{dispatchErr: errors.New("connection reset"), releaseErr: durablebudget.ErrConflict}
	response := serveBudgeted(context.Background(), config.Default(), "/v1/messages", lost, provider(usage, true, estimate))
	if response.Code != http.StatusServiceUnavailable || lost.released != 1 || !slices.Equal(lost.settledNanos, []int64{0}) {
		t.Errorf("lost answer: %d, released %d times, settled %v, want 0", response.Code, lost.released, lost.settledNanos)
	}
}

func TestHardBudgetIgnoresUploads(t *testing.T) {
	repository := &recordingHardBudgetRepository{reserveErr: durablebudget.ErrBudgetExceeded}
	response := serveBudgeted(context.Background(), config.Default(), "/v1/files", repository, provider(nil, false))
	if response.Code != http.StatusNoContent || len(repository.reserveCommands) != 0 {
		t.Fatalf("status = %d, reserve commands = %+v", response.Code, repository.reserveCommands)
	}
}

func TestHardBudgetAdmissionResults(t *testing.T) {
	databaseDown := errors.New("database is down")
	unconfigured := config.Default()
	unconfigured.ControlPlane.Admission.DefaultReservationNanos = 0
	for name, test := range map[string]struct {
		cfg        config.Config
		repository recordingHardBudgetRepository
		status     int
		code       string
		reserved   int
	}{
		"no budget":                 {config.Default(), recordingHardBudgetRepository{reserveErr: durablebudget.ErrNoActivePolicy}, 204, "", 1},
		"exceeded":                  {config.Default(), recordingHardBudgetRepository{reserveErr: durablebudget.ErrBudgetExceeded}, 429, "budget_exceeded", 1},
		"lookup failed":             {config.Default(), recordingHardBudgetRepository{reserveErr: databaseDown}, 503, "budget_authority_unavailable", 1},
		"dispatch mark failed":      {config.Default(), recordingHardBudgetRepository{dispatchErr: databaseDown}, 503, "budget_dispatch_failed", 1},
		"no ceiling, no budget":     {unconfigured, recordingHardBudgetRepository{}, 204, "", 0},
		"no ceiling, budget":        {unconfigured, recordingHardBudgetRepository{limited: true}, 503, "budget_reservation_unconfigured", 0},
		"no ceiling, lookup failed": {unconfigured, recordingHardBudgetRepository{limitedErr: databaseDown}, 503, "budget_authority_unavailable", 0},
	} {
		t.Run(name, func(t *testing.T) {
			repository := &test.repository
			response := serveBudgeted(context.Background(), test.cfg, "/v1/embeddings", repository, provider(nil, false))
			assertErrorCode(t, response, test.status, test.code)
			if len(repository.reserveCommands) != test.reserved {
				t.Fatalf("reserve calls = %d, want %d", len(repository.reserveCommands), test.reserved)
			}
			if repository.dispatched > 0 != (name == "dispatch mark failed") {
				t.Fatalf("dispatch marks = %d without a hold", repository.dispatched)
			}
			if len(repository.settledNanos) != 0 {
				t.Fatalf("settled %v for a request that reached no provider", repository.settledNanos)
			}
		})
	}
}

func TestHardBudgetNeedsARepository(t *testing.T) {
	var missing *durablebudget.Repository
	for name, repository := range map[string]HardBudgetRepository{"nil": nil, "nil pointer": missing} {
		t.Run(name, func(t *testing.T) {
			response := serveBudgeted(context.Background(), config.Default(), "/v1/embeddings", repository, func(*gin.Context) {
				t.Error("the request ran without a budget check")
			})
			assertErrorCode(t, response, http.StatusServiceUnavailable, "budget_authority_unavailable")
		})
	}
}

type evaluationBudgetStore struct {
	budgets    []store.Budget
	budgetsErr error
	report     store.UsageReport
	usageErr   error
	asked      store.UsageFilter
}

func (s *evaluationBudgetStore) ListBudgets(context.Context, string) ([]store.Budget, error) {
	return s.budgets, s.budgetsErr
}

func (s *evaluationBudgetStore) GetUsage(_ context.Context, filter store.UsageFilter) (store.UsageReport, error) {
	s.asked = filter
	return s.report, s.usageErr
}

func TestEvaluationBudgetFailsClosed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	databaseDown := errors.New("database is down")
	hard := []store.Budget{{ID: "budget", Mode: store.BudgetModeHard, LimitRequests: 10}}
	costs := []store.Budget{{ID: "budget", Mode: store.BudgetModeHard, LimitUSD: 2}}
	unlimited := []store.Budget{{ID: "budget", Mode: store.BudgetModeHard}}
	for name, test := range map[string]struct {
		store  EvaluationBudgetStore
		status int
		code   string
	}{
		"below the limit":       {&evaluationBudgetStore{budgets: hard, report: store.UsageReport{TotalRequests: 9, TotalCost: 3}}, 204, ""},
		"at the limit":          {&evaluationBudgetStore{budgets: hard, report: store.UsageReport{TotalRequests: 10}}, 429, "budget_exceeded"},
		"costs below the limit": {&evaluationBudgetStore{budgets: costs, report: store.UsageReport{TotalRequests: 9, TotalCost: 1.9}}, 204, ""},
		"costs at the limit":    {&evaluationBudgetStore{budgets: costs, report: store.UsageReport{TotalCost: 2}}, 429, "budget_exceeded"},
		"no limit":              {&evaluationBudgetStore{budgets: unlimited, report: store.UsageReport{TotalRequests: 9, TotalCost: 3}}, 204, ""},
		"unknown budgets":       {&evaluationBudgetStore{budgetsErr: databaseDown}, 503, "budget_authority_unavailable"},
		"unknown usage":         {&evaluationBudgetStore{budgets: hard, usageErr: databaseDown}, 503, "budget_authority_unavailable"},
		"no store":              {nil, 503, "budget_authority_unavailable"},
	} {
		for _, mode := range []config.AuthMode{config.AuthModeVirtualKeys, config.AuthModeExternal} {
			t.Run(name+"/"+string(mode), func(t *testing.T) {
				cfg := config.Default()
				cfg.Auth.Mode = mode
				holder := gwruntime.NewHolder(&cfg, nil)
				engine := gin.New()
				engine.Use(func(c *gin.Context) {
					SetRuntimeSnapshot(c, holder.Current())
					SetAuthContext(c, AuthContext{ProjectID: "project"})
				}, Budget(holder, test.store, nil, nil, discardLog(), nil))
				engine.POST("/v1/embeddings", func(c *gin.Context) { c.Status(http.StatusNoContent) })
				// A failed lookup must not be remembered as "no budgets".
				for range 2 {
					response := httptest.NewRecorder()
					engine.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil))
					assertErrorCode(t, response, test.status, test.code)
				}
				if database, ok := test.store.(*evaluationBudgetStore); ok && database.budgetsErr == nil && database.asked.ProjectID != "project" {
					t.Errorf("the usage of the project %q decides", database.asked.ProjectID)
				}
			})
		}
	}
}

func TestEvaluationBudgetReportsARefusal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Auth.Mode = config.AuthModeVirtualKeys
	holder := gwruntime.NewHolder(&cfg, nil)
	recorder, trail := metrics.NewRecorder(), &auditTrail{}
	audit := store.NewAsyncAuditLogger(trail, discardLog(), store.LoggerConfig{})
	database := &evaluationBudgetStore{
		budgets: []store.Budget{{ID: "budget", Name: "Monthly", Mode: store.BudgetModeHard, LimitRequests: 10, Window: "monthly"}},
		report:  store.UsageReport{TotalRequests: 10, TotalCost: 3},
	}
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		SetRequestID(c, "request")
		SetRuntimeSnapshot(c, holder.Current())
		SetAuthContext(c, AuthContext{KeyID: "key", OrganizationID: "organization", ProjectID: "project"})
	}, Budget(holder, database, recorder, audit, discardLog(), nil))
	engine.POST("/v1/embeddings", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	assertErrorCode(t, serve(engine, httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil)), http.StatusTooManyRequests, "budget_exceeded")

	trail.want(t, "a refusal", audit, "budget.denied")
	for _, want := range []string{`"budget_name":"Monthly"`, `"limit_requests":10`, `"total_requests":10`, `"window":"monthly"`, `"request_path":"/v1/embeddings"`} {
		if got := trail.events[0].MetadataJSON; !strings.Contains(got, want) {
			t.Errorf("the event lacks %s: %s", want, got)
		}
	}
	scrape := serve(recorder.Handler(), httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `polaris_budget_denials_total{operation="embeddings"} 1`; !strings.Contains(scrape.Body.String(), want) {
		t.Errorf("the metrics lack %s", want)
	}
}

func TestBudgetNeedsRuntimeConfiguration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/v1/embeddings", Budget(nil, nil, nil, nil, discardLog(), nil), func(*gin.Context) {
		t.Error("the request ran without knowing whether budgets apply")
	})
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil))
	assertErrorCode(t, response, http.StatusServiceUnavailable, "runtime_unavailable")
}

func TestEvaluationBudgetWindows(t *testing.T) {
	now := time.Date(2026, time.March, 31, 15, 4, 5, 0, time.UTC)
	for window, start := range map[string]time.Time{
		"":          time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC),
		"monthly":   time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC),
		" Daily ":   time.Date(2026, time.March, 31, 0, 0, 0, 0, time.UTC),
		"something": time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC),
	} {
		filter := budgetWindow(now, window)
		if filter.From == nil || !filter.From.Equal(start) || filter.To == nil || !filter.To.After(now) {
			t.Errorf("window %q = %v to %v, want it to start at %v", window, filter.From, filter.To, start)
		}
	}
	if filter := budgetWindow(now, "lifetime"); filter.From != nil || filter.To != nil {
		t.Errorf("lifetime = %v to %v, want no limits", filter.From, filter.To)
	}
}
