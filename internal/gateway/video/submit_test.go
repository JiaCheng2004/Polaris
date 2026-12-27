package video

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/durable/jobs"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
)

func TestSubmission(t *testing.T) {
	g := newGateway(t, nil)
	response := g.create(request, "a")
	created := decode[modality.VideoJob](t, response, http.StatusOK)
	if !regexp.MustCompile(`^vid_[0-9a-f-]{36}$`).MatchString(created.JobID) || created.Status != "queued" || created.EstimatedTime != 30 || created.Model != film {
		t.Errorf("job = %+v", created)
	}
	if model := response.Header().Get("X-Polaris-Resolved-Model"); model != film {
		t.Errorf("resolved model = %q", model)
	}

	record := g.jobs.only(t)
	var where origin
	if err := json.Unmarshal(record.ResultPayload, &where); err != nil || where != (origin{"replicate", film, "active", "theirs"}) {
		t.Errorf("origin = %+v, %v", where, err)
	}
	if idPrefix+record.ID != created.JobID || record.TenantID != "project" || record.State != jobs.JobRunning || record.Kind != "video.generate" || !g.jobs.marked {
		t.Errorf("record = %+v", record)
	}
	if strings.Contains(string(record.RequestPayload), "sea") {
		t.Errorf("the record contains the prompt: %s", record.RequestPayload)
	}

	outcome := g.reported()
	if outcome.VideoSeconds != 8 || !outcome.UsageComplete || outcome.StatusCode != http.StatusOK || outcome.Model != film || outcome.Provider != "replicate" {
		t.Errorf("outcome = %+v", outcome)
	}
	if spent := g.budget.spent(); spent != requestCost || g.budget.reserved[0] != requestCost {
		t.Errorf("reserved %d, spent %d", g.budget.reserved, spent)
	}

	// The same key gives the same job.
	if again := g.create(request, "a"); again.Body.String() != response.Body.String() || again.Header().Get("Idempotency-Replayed") != "true" {
		t.Errorf("replay = %s", again.Body)
	}
	if calls := g.provider.count("generate " + film); calls != 1 {
		t.Errorf("the provider was called %d times", calls)
	}
}

// What comes of a submission has to agree in four places: in the answer, in the
// record, in the budget, and in what a retry with the same key gets.
func TestFailedSubmissions(t *testing.T) {
	const free = idempotency.Outcome("")
	answers := func(status int) func(context.Context) (*modality.VideoJob, error) {
		return func(ctx context.Context) (*modality.VideoJob, error) { return nil, exchange(ctx, status) }
	}
	for name, test := range map[string]struct {
		provider func(context.Context) (*modality.VideoJob, error)
		status   int
		code     string // of the error, or in the record if there is none
		state    jobs.JobState
		spent    int64
		key      idempotency.Outcome
	}{
		"bad request":     {answers(400), 400, "provider_bad_request", jobs.JobFailed, 0, free},
		"rate limit":      {answers(429), 429, "provider_rate_limit", jobs.JobFailed, 0, free},
		"bad credentials": {answers(401), 502, "provider_auth_failed", jobs.JobFailed, 0, free},
		"no credit":       {answers(402), 429, "quota_exceeded", jobs.JobFailed, 0, free},
		"not connected":   {answers(unreachable), 502, "provider_transport_error", jobs.JobFailed, 0, free},
		"server error":    {answers(500), 502, "provider_server_error", jobs.JobFailed, 0, free},
		"unavailable":     {answers(503), 502, "provider_server_error", jobs.JobFailed, 0, free},
		"conflict":        {answers(409), 502, "provider_error", jobs.JobFailed, 0, free},
		"gateway timeout": {answers(504), 202, "provider_server_error", jobs.JobIndeterminate, requestCost, idempotency.OutcomeReplay},
		"lost answer":     {answers(brokenOff), 202, "provider_transport_error", jobs.JobIndeterminate, requestCost, idempotency.OutcomeReplay},
		"unusable request": {func(context.Context) (*modality.VideoJob, error) {
			return nil, apierror.InvalidRequest("seed_not_supported", "seed", "No.")
		}, 400, "seed_not_supported", jobs.JobFailed, 0, free},
		"refusal in an answer with status 200": {func(ctx context.Context) (*modality.VideoJob, error) {
			return nil, errors.Join(exchange(ctx, 200), apierror.InvalidRequest("content_filter", "", "Not this."))
		}, 400, "content_filter", jobs.JobFailed, 0, free},
		"limit in an answer with status 200": {func(ctx context.Context) (*modality.VideoJob, error) {
			return nil, errors.Join(exchange(ctx, 200), apierror.NewError(429, "rate_limit_error", "provider_rate_limit", "", "Later."))
		}, 429, "provider_rate_limit", jobs.JobFailed, 0, free},
		"no job": {func(ctx context.Context) (*modality.VideoJob, error) { return nil, exchange(ctx, 201) }, 202, "provider_invalid_response", jobs.JobIndeterminate, requestCost, idempotency.OutcomeReplay},
		"job without an identifier": {func(ctx context.Context) (*modality.VideoJob, error) {
			return &modality.VideoJob{JobID: " "}, exchange(ctx, 201)
		}, 202, "provider_invalid_response", jobs.JobIndeterminate, requestCost, idempotency.OutcomeReplay},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, nil)
			g.provider.generate = func(ctx context.Context, _ *modality.VideoRequest) (*modality.VideoJob, error) {
				return test.provider(ctx)
			}
			response := g.create(request, "a")
			record := g.jobs.only(t)
			if test.status == http.StatusAccepted {
				job := decode[modality.VideoJob](t, response, test.status)
				if job != (modality.VideoJob{JobID: idPrefix + record.ID, Status: "indeterminate", Model: film}) {
					t.Errorf("job = %+v", job)
				}
			} else {
				wantError(t, response, test.status, test.code)
			}
			if record.State != test.state || record.ErrorCode != test.code || record.ErrorMessage == "" {
				t.Errorf("record = %s, %q, %q", record.State, record.ErrorCode, record.ErrorMessage)
			}
			if spent := g.budget.spent(); spent != test.spent {
				t.Errorf("spent = %d, want %d", spent, test.spent)
			}
			if key := g.keys.state("a"); key != test.key {
				t.Errorf("the key is %q, want %q", key, test.key)
			}
			if outcome := g.reported(); outcome.StatusCode != test.status || outcome.ErrorType == "" || outcome.VideoSeconds != 0 {
				t.Errorf("outcome = %+v", outcome)
			}

			g.provider.generate = nil
			again := g.create(request, "a")
			if test.key == free {
				decode[modality.VideoJob](t, again, http.StatusOK)
			} else if again.Body.String() != response.Body.String() {
				t.Errorf("replay = %s, want %s", again.Body, response.Body)
			}
		})
	}
}

func TestOpenCircuitStartsNothing(t *testing.T) {
	g := newGateway(t, nil)
	g.manager.Reconfigure(reliability.Config{Breaker: reliability.BreakerConfig{ErrorRate: 0.5, MinSamples: 1, OpenFor: time.Hour, HalfOpenProbes: 1}})
	g.provider.generate = func(ctx context.Context, _ *modality.VideoRequest) (*modality.VideoJob, error) {
		return nil, exchange(ctx, 500)
	}
	wantError(t, g.create(request, "a"), http.StatusBadGateway, "provider_server_error")
	wantError(t, g.create(request, "b"), http.StatusServiceUnavailable, "provider_unavailable")
	if spent := g.budget.spent(); spent != 0 {
		t.Errorf("spent = %d", spent)
	}
	if key := g.keys.state("b"); key != "" {
		t.Errorf("the key is %q although nothing was sent", key)
	}
}

func TestCallerWhoHangsUpGetsTheJobLater(t *testing.T) {
	g := newGateway(t, nil)
	ctx, hangUp := context.WithCancel(t.Context())
	g.provider.generate = func(ctx context.Context, _ *modality.VideoRequest) (*modality.VideoJob, error) {
		hangUp()
		return &modality.VideoJob{JobID: "theirs"}, exchange(ctx, http.StatusCreated)
	}
	g.send(ctx, http.MethodPost, "/v1/videos", request, "Idempotency-Key", "a")
	again := g.create(request, "a")
	if job := decode[modality.VideoJob](t, again, http.StatusOK); job.JobID != idPrefix+g.jobs.only(t).ID || again.Header().Get("Idempotency-Replayed") != "true" {
		t.Errorf("job = %+v", job)
	}
	if calls := g.provider.count("generate " + film); calls != 1 {
		t.Errorf("the provider was called %d times", calls)
	}
}

func TestSubmissionEndsInTime(t *testing.T) {
	for name, deadline := range map[string]time.Duration{"its own limit": time.Hour, "the deadline of the request": time.Minute} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newGateway(t, func(cfg *config.Config, _ *Deps) { cfg.Reliability.AttemptBudget.RequestDeadline = deadline })
				g.provider.generate = func(ctx context.Context, _ *modality.VideoRequest) (*modality.VideoJob, error) {
					attempt, err := execution.Begin(ctx, "replicate")
					if err != nil {
						return nil, err
					}
					defer attempt.Finish()
					<-ctx.Done()
					attempt.Fail(ctx.Err())
					return nil, apierror.ProviderTransportError(ctx.Err(), "Replicate")
				}
				start := time.Now()
				decode[modality.VideoJob](t, g.create(request, "a"), http.StatusAccepted)
				if took, want := time.Since(start), min(deadline, submitTime); took != want {
					t.Errorf("the submission took %s, want %s", took, want)
				}
				if record := g.jobs.only(t); record.State != jobs.JobIndeterminate || record.ErrorCode != "provider_timeout" {
					t.Errorf("record = %+v", record)
				}
			})
		})
	}
}

// The provider must not be called unless everybody would know about it after a crash.
func TestSubmissionNeedsItsRecords(t *testing.T) {
	broken := errors.New("the database is down")
	for name, test := range map[string]struct {
		breaks func(*gateway)
		code   string
		state  jobs.JobState // empty if there is no job
	}{
		"no job":            {func(g *gateway) { g.jobs.fail["BeginInline"] = broken }, "store_unavailable", ""},
		"job not marked":    {func(g *gateway) { g.jobs.fail["MarkDispatched"] = broken }, "store_unavailable", jobs.JobFailed},
		"key not marked":    {func(g *gateway) { g.keys.unmarked = broken }, "idempotency_dispatch_failed", jobs.JobFailed},
		"budget not marked": {func(g *gateway) { g.budget.unmarked = broken }, "budget_dispatch_failed", jobs.JobFailed},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, nil)
			test.breaks(g)
			wantError(t, g.create(request, "a"), http.StatusServiceUnavailable, test.code)
			if g.provider.count("generate "+film) != 0 || g.budget.spent() != 0 || g.keys.state("a") != "" {
				t.Errorf("calls %d, spent %d, key %q", g.provider.count("generate "+film), g.budget.spent(), g.keys.state("a"))
			}
			if test.state == "" {
				return
			}
			if record := g.jobs.only(t); record.State != test.state || record.ErrorCode != test.code {
				t.Errorf("record = %+v", record)
			}
		})
	}

	g := newGateway(t, func(_ *config.Config, deps *Deps) { deps.Jobs = nil })
	wantError(t, g.create(request, "a"), http.StatusServiceUnavailable, "job_authority_unavailable")
	wantError(t, g.get("vid_6f1c3a52-7a0c-4a43-9d1a-1a2b3c4d5e6f"), http.StatusServiceUnavailable, "job_authority_unavailable")
}

// Nothing is started for a caller who has gone before the provider was called, and the
// key can be used again.
func TestCallerWhoHangsUpEarly(t *testing.T) {
	for method, state := range map[string]jobs.JobState{"BeginInline": "", "MarkDispatched": jobs.JobFailed} {
		g := newGateway(t, nil)
		ctx, hangUp := context.WithCancel(t.Context())
		g.jobs.during = func(name string) {
			if name == method {
				hangUp()
			}
		}
		response := g.send(ctx, http.MethodPost, "/v1/videos", request, "Idempotency-Key", "a")
		if response.Code != 499 || len(g.provider.calls) != 0 || g.budget.spent() != 0 || g.keys.state("a") != "" {
			t.Errorf("%s: status %d, calls %q, spent %d, key %q", method, response.Code, g.provider.calls, g.budget.spent(), g.keys.state("a"))
		}
		if state != "" && g.jobs.only(t).State != state {
			t.Errorf("%s: record = %+v", method, g.jobs.only(t))
		}
	}
}

func TestOutcomeThatCannotBeRecorded(t *testing.T) {
	broken := errors.New("the database is down")
	t.Run("accepted", func(t *testing.T) {
		g := newGateway(t, nil)
		g.jobs.fail["Complete"] = broken
		wantError(t, g.create(request, "a"), http.StatusServiceUnavailable, "job_persistence_failed")
		// The job exists, so it costs, and a retry must not start another one.
		if spent, key := g.budget.spent(), g.keys.state("a"); spent != requestCost || key != idempotency.OutcomeIndeterminate {
			t.Errorf("spent %d, key %q", spent, key)
		}
		if outcome := g.reported(); outcome.StatusCode != http.StatusServiceUnavailable || outcome.VideoSeconds != 8 {
			t.Errorf("outcome = %+v", outcome)
		}
	})
	t.Run("refused", func(t *testing.T) {
		g := newGateway(t, nil)
		g.jobs.fail["Complete"] = broken
		g.provider.generate = func(ctx context.Context, _ *modality.VideoRequest) (*modality.VideoJob, error) {
			return nil, exchange(ctx, 400)
		}
		wantError(t, g.create(request, "a"), http.StatusBadRequest, "provider_bad_request")
	})
	t.Run("unknown", func(t *testing.T) {
		g := newGateway(t, nil)
		g.jobs.fail["Complete"] = broken
		g.provider.generate = func(ctx context.Context, _ *modality.VideoRequest) (*modality.VideoJob, error) {
			return nil, exchange(ctx, brokenOff)
		}
		job := decode[modality.VideoJob](t, g.create(request, "a"), http.StatusAccepted)
		// Until the maintenance of the database notices, the job seems to be on its way.
		if status := decode[modality.VideoStatus](t, g.get(job.JobID), http.StatusOK); status.Status != modality.VideoQueued {
			t.Errorf("status = %+v", status)
		}
		wantError(t, g.cancel(job.JobID), http.StatusConflict, "job_not_cancelable")
		wantError(t, g.content(job.JobID), http.StatusConflict, "job_not_ready")
	})
}

func TestBudgetRefusalComesFirst(t *testing.T) {
	g := newGateway(t, nil)
	g.budget.refusal = budget.ErrBudgetExceeded
	wantError(t, g.create(request, "a"), http.StatusTooManyRequests, "budget_exceeded")
	if len(g.jobs.jobs) != 0 || len(g.provider.calls) != 0 || g.keys.state("a") != "" {
		t.Errorf("%d jobs, calls %q, key %q", len(g.jobs.jobs), g.provider.calls, g.keys.state("a"))
	}
}

func TestVideosCostWhatTheRequestAsksFor(t *testing.T) {
	for name, test := range map[string]struct {
		options string
		cost    int64
	}{
		"plain":          {``, 800},
		"with an image":  {`,"first_frame":"https://example.com/sea.png"`, 800},
		"with sound":     {`,"with_audio":true`, 1600},
		"of a high size": {`,"with_audio":true,"resolution":"720p"`, 16000},
	} {
		g := newGateway(t, nil)
		body := `{"model":"` + film + `","prompt":"A quiet sea","duration":8` + test.options + `}`
		decode[modality.VideoJob](t, g.create(body, "a"), http.StatusOK)
		if g.budget.reserved[0] != test.cost || g.budget.spent() != test.cost {
			t.Errorf("%s: reserved %d, spent %d, want %d", name, g.budget.reserved, g.budget.spent(), test.cost)
		}
	}
}

func TestVideosWithoutAPriceCostTheConfiguredAmount(t *testing.T) {
	g := newGateway(t, func(cfg *config.Config, _ *Deps) {
		cfg.ControlPlane.Admission.OperationReservations = map[string]int64{"videos": 5000}
	})
	g.holder.SwapPricing(perSecond{unknown: true})
	decode[modality.VideoJob](t, g.create(request, "a"), http.StatusOK)
	if g.budget.reserved[0] != 5000 || g.budget.spent() != 5000 {
		t.Errorf("reserved %d, spent %d", g.budget.reserved, g.budget.spent())
	}
}
