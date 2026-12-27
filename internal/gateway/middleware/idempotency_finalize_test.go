package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

// recordingDurableIdempotencyRepository records what happens to one claim.
type recordingDurableIdempotencyRepository struct {
	command     durableidempotency.ClaimCommand
	observed    durableidempotency.Claim
	claimErr    error
	dispatchErr error
	completeErr error
	result      durableidempotency.Result
	calls       []string
}

func (r *recordingDurableIdempotencyRepository) record(ctx context.Context, call string) error {
	r.calls = append(r.calls, call)
	return ctx.Err()
}

func (r *recordingDurableIdempotencyRepository) Claim(ctx context.Context, command durableidempotency.ClaimCommand) (durableidempotency.Claim, error) {
	r.command = command
	if err := ctx.Err(); err != nil {
		return durableidempotency.Claim{}, err
	}
	if r.claimErr != nil || r.observed.Outcome != "" {
		return r.observed, r.claimErr
	}
	return durableidempotency.Claim{
		Outcome: durableidempotency.OutcomeAcquired,
		Record: durableidempotency.Record{
			ID: command.RecordID, ProjectID: command.ProjectID, Operation: command.Operation, ClaimToken: "claim-token",
		},
		InputHash: command.InputHash,
	}, nil
}

func (r *recordingDurableIdempotencyRepository) MarkDispatched(ctx context.Context, _ durableidempotency.Claim) error {
	return errors.Join(r.record(ctx, "dispatch"), r.dispatchErr)
}

func (r *recordingDurableIdempotencyRepository) Complete(ctx context.Context, _ durableidempotency.Claim, result durableidempotency.Result) error {
	r.result = result
	return errors.Join(r.record(ctx, "complete"), r.completeErr)
}

func (r *recordingDurableIdempotencyRepository) MarkIndeterminate(ctx context.Context, _ durableidempotency.Claim, _ string) error {
	return r.record(ctx, "indeterminate")
}

func (r *recordingDurableIdempotencyRepository) Release(ctx context.Context, _ durableidempotency.Claim) error {
	return r.record(ctx, "release")
}

func serveDurable(ctx context.Context, cfg config.Config, repository DurableIdempotencyRepository, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	return serveDurableKey(ctx, cfg, repository, "video-attempt-1", handler)
}

func serveDurableKey(ctx context.Context, cfg config.Config, repository DurableIdempotencyRepository, key string, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	cfg.Auth.Mode = config.AuthModeProject
	holder := gwruntime.NewHolder(&cfg, nil)
	router := gin.New()
	router.POST("/v1/videos",
		gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) { c.AbortWithStatus(http.StatusInternalServerError) }),
		func(c *gin.Context) {
			SetRuntimeSnapshot(c, holder.Current())
			SetAuthContext(c, AuthContext{ProjectID: "project-1"})
		},
		Idempotency(holder, nil, nil, "/v1/videos", repository),
		handler,
	)
	request := httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(`{"model":"video"}`)).WithContext(ctx)
	request.Header.Set("Idempotency-Key", key)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func TestDurableIdempotencyKeepsOnlyFinalResponses(t *testing.T) {
	answer := func(status int) gin.HandlerFunc {
		return func(c *gin.Context) { c.JSON(status, gin.H{"status": status}) }
	}
	silent := func(*gin.Context) {}
	broken := func(c *gin.Context) {
		answer(http.StatusOK)(c)
		panic("handler bug")
	}
	after := func(exposure execution.Exposure, handler gin.HandlerFunc) gin.HandlerFunc {
		return func(c *gin.Context) {
			SetRequestOutcome(c, RequestOutcome{Exposure: exposure})
			handler(c)
		}
	}
	for _, test := range []struct {
		name       string
		dispatch   bool
		callerGone bool
		handler    gin.HandlerFunc
		want       string
	}{
		{"success without a provider call", false, false, answer(201), "complete"},
		{"guardrail refusal", false, false, answer(400), "release"},
		{"budget refusal", false, false, answer(429), "release"},
		{"gateway failure", false, false, answer(503), "release"},
		{"no response", false, false, silent, "release"},
		{"panic before the call", false, false, broken, "release"},
		{"caller gone before the call", false, true, answer(200), "release"},
		{"caller gone before the call, no response", false, true, silent, "release"},

		{"accepted job", true, false, answer(200), "complete"},
		{"refused after the call", true, false, answer(422), "complete"},
		{"provider failure", true, false, answer(502), "indeterminate"},
		{"no response after the call", true, false, silent, "indeterminate"},
		{"panic after the call", true, false, broken, "indeterminate"},
		{"caller gone, accepted job", true, true, answer(202), "complete"},
		{"caller gone, provider failure", true, true, answer(502), "indeterminate"},
		{"caller gone, no response", true, true, silent, "indeterminate"},

		{"provider unreachable", true, false, after(execution.Unsent, answer(502)), "release"},
		{"circuit open", true, false, after(execution.Unsent, answer(503)), "release"},
		{"circuit open, no response", true, false, after(execution.Unsent, silent), "release"},
		{"refused by the provider", true, false, after(execution.Refused, answer(429)), "release"},
		{"credentials refused by the provider", true, false, after(execution.Refused, answer(502)), "release"},
	} {
		t.Run(test.name, func(t *testing.T) {
			repository := &recordingDurableIdempotencyRepository{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			serveDurable(ctx, config.Default(), repository, func(c *gin.Context) {
				if test.dispatch {
					for range 2 {
						if err := MarkIdempotencyDispatched(c); err != nil {
							t.Errorf("MarkIdempotencyDispatched() error = %v", err)
						}
					}
				}
				if test.callerGone {
					cancel()
				}
				test.handler(c)
			})
			want := []string{test.want}
			if test.dispatch {
				want = []string{"dispatch", test.want}
			}
			if !slices.Equal(repository.calls, want) {
				t.Fatalf("repository calls = %v, want %v", repository.calls, want)
			}
		})
	}
}

func TestDurableIdempotencyStoresTheWholeResponse(t *testing.T) {
	repository := &recordingDurableIdempotencyRepository{}
	ctx, cancel := context.WithCancel(context.Background())
	response := serveDurable(ctx, config.Default(), repository, func(c *gin.Context) {
		if err := MarkIdempotencyDispatched(c); err != nil {
			t.Error(err)
		}
		cancel()
		c.Header("X-Polaris-Resolved-Model", "video")
		c.Header("Set-Cookie", "secret")
		c.JSON(http.StatusOK, gin.H{"job_id": "video-1"})
	})
	var headers map[string]string
	if err := json.Unmarshal(repository.result.Headers, &headers); err != nil {
		t.Fatal(err)
	}
	if repository.result.Status != http.StatusOK || string(repository.result.Body) != response.Body.String() ||
		headers["X-Polaris-Resolved-Model"] != "video" || len(headers) != 2 {
		t.Fatalf("stored response = %d %s %v", repository.result.Status, repository.result.Body, headers)
	}
}

func TestDurableIdempotencyGivesUpAResponseItCannotStore(t *testing.T) {
	repository := &recordingDurableIdempotencyRepository{completeErr: durableidempotency.ErrInvalidResult}
	serveDurable(context.Background(), config.Default(), repository, func(c *gin.Context) {
		if err := MarkIdempotencyDispatched(c); err != nil {
			t.Error(err)
		}
		c.String(http.StatusOK, "too large")
	})
	if want := []string{"dispatch", "complete", "indeterminate"}; !slices.Equal(repository.calls, want) {
		t.Fatalf("repository calls = %v, want %v", repository.calls, want)
	}
}

func TestDurableIdempotencyLeavesACommittedCompletionAlone(t *testing.T) {
	repository := &recordingDurableIdempotencyRepository{}
	serveDurable(context.Background(), config.Default(), repository, func(c *gin.Context) {
		MarkDurableIdempotencyCompleted(c)
		c.Status(http.StatusCreated)
	})
	if len(repository.calls) != 0 {
		t.Fatalf("repository calls = %v, want none", repository.calls)
	}
}

func TestDurableIdempotencyReadsTheRequest(t *testing.T) {
	for name, test := range map[string]struct {
		key    string
		status int
		code   string
	}{
		"longest key":  {strings.Repeat("k", 255), http.StatusNoContent, ""},
		"too long key": {strings.Repeat("k", 256), http.StatusBadRequest, "invalid_idempotency_key"},
		"blank key":    {" ", http.StatusBadRequest, "idempotency_key_required"},
	} {
		repository := &recordingDurableIdempotencyRepository{}
		response := serveDurableKey(t.Context(), config.Default(), repository, test.key, func(c *gin.Context) {
			if body, err := io.ReadAll(c.Request.Body); err != nil || string(body) != `{"model":"video"}` {
				t.Errorf("%s: the handler reads %q, %v", name, body, err)
			}
			c.Status(http.StatusNoContent)
		})
		assertErrorCode(t, response, test.status, test.code)
	}
}

// Without the mark, a repeated request could pay for the same work twice.
func TestDurableIdempotencyStopsAtAFailedMark(t *testing.T) {
	repository := &recordingDurableIdempotencyRepository{dispatchErr: errors.New("database is down")}
	serveDurable(t.Context(), config.Default(), repository, func(c *gin.Context) {
		for range 2 {
			if err := MarkIdempotencyDispatched(c); !errors.Is(err, repository.dispatchErr) {
				t.Errorf("MarkIdempotencyDispatched() error = %v", err)
			}
		}
		httputil.WriteError(c, apierror.StoreUnavailable(repository.dispatchErr))
	})
	if !slices.Equal(repository.calls, []string{"dispatch", "release"}) {
		t.Errorf("calls = %v, want one attempt, and the key to be released", repository.calls)
	}
}

// The statement can have taken the key when the caller leaves, so it has to end.
func TestDurableIdempotencyFreesTheKeyOfACallerWhoLeaves(t *testing.T) {
	gone, leave := context.WithCancel(context.Background())
	leave()
	repository := &recordingDurableIdempotencyRepository{}
	serveDurable(gone, config.Default(), repository, func(c *gin.Context) { httputil.WriteError(c, apierror.Disconnected(c.Request.Context().Err())) })
	if !slices.Equal(repository.calls, []string{"release"}) {
		t.Errorf("calls = %v, want the key to be released", repository.calls)
	}
}

func TestDurableIdempotencyLeaseCoversTheRequest(t *testing.T) {
	for _, test := range []struct{ deadline, retention, want time.Duration }{
		{15 * time.Minute, 24 * time.Hour, 15*time.Minute + idempotencyLeaseMargin},
		{24 * time.Hour, 30 * 24 * time.Hour, 24*time.Hour + idempotencyLeaseMargin},
	} {
		cfg := config.Default()
		cfg.Reliability.AttemptBudget.RequestDeadline = test.deadline
		cfg.Reliability.Idempotency.TTL = test.retention
		repository := &recordingDurableIdempotencyRepository{}
		serveDurable(context.Background(), cfg, repository, func(c *gin.Context) { c.Status(http.StatusNoContent) })
		if got := repository.command; got.LeaseDuration != test.want || got.Retention != test.retention {
			t.Errorf("deadline %s: lease = %s, retention = %s, want %s and %s", test.deadline, got.LeaseDuration, got.Retention, test.want, test.retention)
		}
	}
}

func TestDurableIdempotencyAnswersForAnEarlierRequest(t *testing.T) {
	stored := durableidempotency.Record{Result: &durableidempotency.Result{
		Status: http.StatusAccepted, Headers: json.RawMessage(`{"Content-Type":"application/json"}`), Body: []byte(`{"job_id":"first"}`),
	}}
	for name, test := range map[string]struct {
		repository DurableIdempotencyRepository
		status     int
		code       string
	}{
		"replay":        {&recordingDurableIdempotencyRepository{observed: durableidempotency.Claim{Outcome: durableidempotency.OutcomeReplay, Record: stored}}, 202, ""},
		"empty replay":  {&recordingDurableIdempotencyRepository{observed: durableidempotency.Claim{Outcome: durableidempotency.OutcomeReplay}}, 503, "idempotency_record_invalid"},
		"in progress":   {&recordingDurableIdempotencyRepository{observed: durableidempotency.Claim{Outcome: durableidempotency.OutcomeInProgress}}, 409, "idempotency_in_progress"},
		"indeterminate": {&recordingDurableIdempotencyRepository{observed: durableidempotency.Claim{Outcome: durableidempotency.OutcomeIndeterminate}}, 409, "idempotency_indeterminate"},
		"other input":   {&recordingDurableIdempotencyRepository{claimErr: durableidempotency.ErrInputConflict}, 409, "idempotency_key_reuse"},
		"lookup failed": {&recordingDurableIdempotencyRepository{claimErr: errors.New("database is down")}, 503, "idempotency_authority_unavailable"},
		"no repository": {nil, 503, "idempotency_authority_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			response := serveDurable(context.Background(), config.Default(), test.repository, func(*gin.Context) {
				t.Error("the request ran a second time")
			})
			assertErrorCode(t, response, test.status, test.code)
			if name == "replay" && (response.Body.String() != `{"job_id":"first"}` || response.Header().Get("Idempotency-Replayed") != "true") {
				t.Fatalf("replayed response = %s %v", response.Body, response.Header())
			}
		})
	}
}

type brokenIdempotencyStore struct{ fakeIdemStore }

func (*brokenIdempotencyStore) CheckIdempotencyKey(context.Context, string, string, string) (*store.IdempotencyKey, bool, error) {
	return nil, false, errors.New("database is down")
}

func TestEvaluationIdempotencyDoesNotRunAnUncheckedKey(t *testing.T) {
	calls := 0
	response := doIdem(newIdemTestEngine(&brokenIdempotencyStore{}, &calls), "key", `{}`)
	assertErrorCode(t, response, http.StatusServiceUnavailable, "idempotency_authority_unavailable")
	if calls != 0 {
		t.Fatal("the request ran although its key could not be checked")
	}
}

func TestEvaluationIdempotencyDoesNotStoreAMissingResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	holder := gwruntime.NewHolder(&cfg, nil)
	stored := newFakeIdemStore()
	engine := gin.New()
	engine.POST("/job", Idempotency(holder, stored, nil, "/v1/job", nil), func(*gin.Context) {})
	doIdem(engine, "key", `{}`)
	if len(stored.m) != 0 {
		t.Fatalf("a request without a response was stored: %+v", stored.m)
	}
}

func assertErrorCode(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if response.Body.Len() > 0 {
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("response is not one JSON document: %s", response.Body)
		}
	}
	if response.Code != status || body.Error.Code != code {
		t.Fatalf("response = %d %q, want %d %q", response.Code, body.Error.Code, status, code)
	}
}
