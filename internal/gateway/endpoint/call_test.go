package endpoint

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	durablebudget "github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/execution/executiontest"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
)

var embedder = provider.Model{ID: "openai/text-embedding-3-small", Provider: "openai", Modality: modality.ModalityEmbed}

// budgets notes in which order the budget of a request is used.
type budgets struct {
	durablebudget.Repository
	journal     []string
	reserveErr  error
	dispatchErr error
}

func (b *budgets) HasActivePolicy(context.Context, string, string) (bool, error) { return true, nil }

func (b *budgets) Reserve(_ context.Context, command durablebudget.ReserveCommand) (durablebudget.Reservation, error) {
	b.journal = append(b.journal, "reserve")
	return durablebudget.Reservation{ID: "id", RequestedNanos: command.AmountNanos}, b.reserveErr
}

func (b *budgets) MarkDispatched(context.Context, string, string) (durablebudget.Reservation, error) {
	b.journal = append(b.journal, "dispatch")
	return durablebudget.Reservation{}, b.dispatchErr
}

func (b *budgets) Settle(context.Context, string, string, int64) (durablebudget.Reservation, error) {
	b.journal = append(b.journal, "settle")
	return durablebudget.Reservation{}, nil
}

func (b *budgets) Release(context.Context, string, string) (durablebudget.Reservation, error) {
	b.journal = append(b.journal, "release")
	return durablebudget.Reservation{}, nil
}

// call makes a budgeted call through Call and returns its outcome.
func call(t *testing.T, ctx context.Context, repository *budgets, recorder *metrics.Recorder, invoke func(context.Context) (int, error)) (*httptest.ResponseRecorder, middleware.RequestOutcome) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Auth.Mode = config.AuthModeProject
	runtime := gwruntime.NewHolder(&cfg, nil)
	var outcome middleware.RequestOutcome
	engine := gin.New()
	engine.POST("/v1/embeddings",
		func(c *gin.Context) {
			middleware.SetAuthContext(c, middleware.AuthContext{OrganizationID: "organization", ProjectID: "project"})
			c.Next()
			outcome, _ = middleware.GetRequestOutcome(c)
		},
		middleware.Budget(runtime, nil, nil, nil, nil, repository),
		httputil.Handle(func(c *gin.Context) error {
			tokens, err := Call(c, Deps{Metrics: recorder}, embedder, UpTo(pricing.EstimateRequest{Model: embedder.ID, InputTokens: 1000}), invoke,
				func(tokens int, outcome *middleware.RequestOutcome) {
					outcome.PromptTokens, outcome.UsageComplete = tokens, true
				})
			if err != nil {
				return err
			}
			c.String(http.StatusOK, fmt.Sprint(tokens))
			return nil
		}),
	)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil).WithContext(ctx))
	return response, outcome
}

func providerErrors(recorder *metrics.Recorder) string {
	scrape := httptest.NewRecorder()
	recorder.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var found []string
	for line := range strings.Lines(scrape.Body.String()) {
		if strings.HasPrefix(line, "polaris_provider_errors_total{") {
			found = append(found, strings.TrimSpace(line))
		}
	}
	return strings.Join(found, "\n")
}

func TestCall(t *testing.T) {
	ctx, gate := executiontest.Record(context.Background())
	repository := &budgets{}
	recorder := metrics.NewRecorder()
	response, outcome := call(t, ctx, repository, recorder, func(ctx context.Context) (int, error) {
		repository.journal = append(repository.journal, "call")
		attempt, err := execution.Begin(ctx, "openai")
		if err != nil {
			return 0, err
		}
		attempt.Finish()
		time.Sleep(5 * time.Millisecond)
		return 7, nil
	})
	if response.Code != http.StatusOK || response.Body.String() != "7" {
		t.Fatalf("response = %d %s", response.Code, response.Body)
	}
	if want := []string{"reserve", "dispatch", "call", "settle"}; !slices.Equal(repository.journal, want) {
		t.Errorf("order = %v, want %v", repository.journal, want)
	}
	if events := gate.Events(); len(events) == 0 || events[0] != "admit openai "+embedder.ID {
		t.Errorf("attempts = %v, want them to name the model", events)
	}
	if outcome.Model != embedder.ID || outcome.Provider != "openai" || outcome.Modality != modality.ModalityEmbed ||
		outcome.StatusCode != http.StatusOK || outcome.PromptTokens != 7 || outcome.ProviderLatencyMs < 5 || outcome.ErrorType != "" {
		t.Errorf("outcome = %+v", outcome)
	}
	if got := providerErrors(recorder); got != "" {
		t.Errorf("a successful call counted as %s", got)
	}
}

func TestCallReportsFailures(t *testing.T) {
	hungUp, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	for name, test := range map[string]struct {
		ctx       context.Context
		err       error
		status    int
		errorType string
		counted   bool
	}{
		"canonical":   {context.Background(), apierror.ProviderAPIError("OpenAI", http.StatusTooManyRequests, apierror.ProviderErrorDetails{}), 429, "rate_limit_error", true},
		"connection":  {context.Background(), errors.New("connection refused"), 502, "provider_error", true},
		"caller gone": {hungUp, errors.New("context canceled"), 499, apierror.ClientDisconnected, false},
	} {
		t.Run(name, func(t *testing.T) {
			repository, recorder := &budgets{}, metrics.NewRecorder()
			response, outcome := call(t, test.ctx, repository, recorder, func(context.Context) (int, error) {
				if test.ctx == hungUp {
					hangUp()
				}
				return 0, test.err
			})
			if response.Code != test.status {
				t.Errorf("status = %d, want %d: %s", response.Code, test.status, response.Body)
			}
			if outcome.Model != embedder.ID || outcome.StatusCode != test.status || outcome.ErrorType != test.errorType || outcome.Exposure != execution.Unsent {
				t.Errorf("outcome = %+v", outcome)
			}
			if got := providerErrors(recorder); (got != "") != test.counted {
				t.Errorf("provider errors = %q", got)
			}
			if !slices.Equal(repository.journal, []string{"reserve", "dispatch", "settle"}) {
				t.Errorf("order = %v", repository.journal)
			}
		})
	}
}

// Nobody but the reports would tell which model a request was for that is charged.
func TestCallThatPanicsIsReported(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	func() {
		defer func() { _ = recover() }()
		_, _ = Dispatch(context.Background(), c, Deps{}, embedder, func(context.Context) (int, error) { panic("bug") }, nil)
	}()
	outcome, _ := middleware.GetRequestOutcome(c)
	if outcome.Model != embedder.ID || outcome.Provider != "openai" || outcome.StatusCode != http.StatusInternalServerError ||
		outcome.ErrorType != "internal_error" || outcome.Exposure != execution.Exposed || outcome.UsageComplete {
		t.Errorf("outcome = %+v", outcome)
	}
}

func TestCallTellsWhatItCanHaveSetOff(t *testing.T) {
	for status, want := range map[int]execution.Exposure{http.StatusTooManyRequests: execution.Refused, http.StatusGatewayTimeout: execution.Exposed} {
		_, outcome := call(t, context.Background(), &budgets{}, nil, func(ctx context.Context) (int, error) {
			attempt, err := execution.Begin(ctx, "openai")
			if err != nil {
				return 0, err
			}
			attempt.Responded(status)
			attempt.Finish()
			return 0, apierror.ProviderAPIError("OpenAI", status, apierror.ProviderErrorDetails{})
		})
		if outcome.Exposure != want {
			t.Errorf("status %d: exposure = %d, want %d", status, outcome.Exposure, want)
		}
	}
}

// The transport repeats a call after some errors, for which a provider can charge as well.
func TestCallCountsWhatALostAnswerCanCost(t *testing.T) {
	for status, complete := range map[int]bool{http.StatusServiceUnavailable: true, http.StatusBadGateway: false} {
		_, outcome := call(t, context.Background(), &budgets{}, nil, func(ctx context.Context) (int, error) {
			for _, status := range []int{status, http.StatusOK} {
				attempt, err := execution.Begin(ctx, "openai")
				if err != nil {
					return 0, err
				}
				attempt.Responded(status)
				attempt.Finish()
			}
			return 7, nil
		})
		if outcome.UsageComplete != complete || outcome.Exposure != execution.Exposed {
			t.Errorf("answered after a %d: %+v", status, outcome)
		}
	}
}

// Without the usage, a request costs its whole reservation.
func TestCallWithoutUsageIsIncomplete(t *testing.T) {
	var c gin.Context
	answer, err := Dispatch(t.Context(), &c, Deps{}, embedder, func(context.Context) (int, error) { return 7, nil }, func(int, *middleware.RequestOutcome) {})
	if outcome, _ := middleware.GetRequestOutcome(&c); err != nil || answer != 7 || outcome.UsageComplete {
		t.Errorf("answer = %d, %v; outcome = %+v", answer, err, outcome)
	}
}

func TestCallNeedsItsBudget(t *testing.T) {
	for name, test := range map[string]struct {
		repository budgets
		status     int
		journal    []string
	}{
		"exhausted":        {budgets{reserveErr: durablebudget.ErrBudgetExceeded}, 429, []string{"reserve"}},
		"no durable start": {budgets{dispatchErr: errors.New("connection refused")}, 503, []string{"reserve", "dispatch", "release"}},
	} {
		t.Run(name, func(t *testing.T) {
			response, outcome := call(t, context.Background(), &test.repository, nil, func(context.Context) (int, error) {
				t.Error("the provider was called")
				return 0, nil
			})
			if response.Code != test.status || outcome.Model != "" {
				t.Errorf("status = %d, outcome = %+v", response.Code, outcome)
			}
			if !slices.Equal(test.repository.journal, test.journal) {
				t.Errorf("order = %v, want %v", test.repository.journal, test.journal)
			}
		})
	}
}
