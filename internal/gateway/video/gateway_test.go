package video

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/durable/jobs"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/gin-gonic/gin"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.ReleaseMode)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const (
	film  = "replicate/acme/film"  // 8 or 12 seconds, can be canceled
	fixed = "replicate/acme/fixed" // cannot be canceled

	request     = `{"model":"default-video","prompt":"A quiet sea","duration":8}`
	requestCost = 800 // the second costs 100 nano-USD
)

// gateway serves the endpoints for projects, or for an evaluation mode, with a
// provider that the test plays.
type gateway struct {
	t        *testing.T
	engine   http.Handler
	holder   *gwruntime.Holder
	metrics  *metrics.Recorder
	manager  *reliability.Manager
	provider *fakeProvider
	jobs     *fakeJobs
	budget   *fakeBudget
	keys     *fakeKeys
	auth     middleware.AuthContext

	mu      sync.Mutex
	outcome middleware.RequestOutcome
	errors  []error
}

func newGateway(t *testing.T, adapt func(*config.Config, *Deps)) *gateway {
	t.Helper()
	g := &gateway{
		t: t, metrics: metrics.NewRecorder(), provider: &fakeProvider{},
		jobs: &fakeJobs{jobs: map[string]*jobs.Job{}, fail: map[string]error{}}, budget: &fakeBudget{}, keys: &fakeKeys{claims: map[string]*idempotency.Claim{}},
		auth: middleware.AuthContext{Mode: "project", OrganizationID: "organization", ProjectID: "project", KeyID: "key"},
	}
	cfg := config.Default()
	cfg.Auth.Mode = config.AuthModeProject
	cfg.Security.TokenSigning = config.KeySetConfig{ActiveKeyID: "first", Keys: map[string]string{"first": strings.Repeat("k", 32)}}
	models := map[string]config.ModelConfig{
		"acme/film": {
			Modality: modality.ModalityVideo, Cancelable: true, AllowedDurations: []int{8, 12}, AspectRatios: []string{"16:9"}, Resolutions: []string{"720p"},
			Capabilities: []modality.Capability{
				modality.CapabilityTextToVideo, modality.CapabilityImageToVideo, modality.CapabilityLastFrame, modality.CapabilityReferenceImages,
				modality.CapabilityVideoInput, modality.CapabilityAudioInput, modality.CapabilityNativeAudio,
			},
		},
		"acme/fixed": {Modality: modality.ModalityVideo, MaxDuration: 10, Capabilities: []modality.Capability{modality.CapabilityTextToVideo}},
	}
	cfg.Providers = map[string]config.ProviderConfig{"replicate": {
		DeploymentID: "active", APIKey: "key", Models: models,
		RuntimeAuthorities: []config.ProviderRuntimeAuthorityConfig{{
			DeploymentID: "retired", APIKey: "old", RetainUntil: time.Now().UTC().Add(time.Hour).Format(time.RFC3339), Models: models,
		}},
	}}
	cfg.Routing.Aliases = map[string]string{"default-video": film}
	deps := Deps{Jobs: g.jobs}
	if adapt != nil {
		adapt(&cfg, &deps)
	}
	registry, warnings, err := provider.New(&cfg)
	if err != nil || len(warnings) > 0 {
		t.Fatalf("%v (%q)", err, warnings)
	}
	g.holder = gwruntime.NewHolderWithPricing(&cfg, registry, perSecond{})
	g.manager = reliability.NewManager(reliability.Config{}, g.metrics)
	deps.Deps = endpoint.Deps{Runtime: g.holder, Metrics: g.metrics}
	handler := New(deps)
	handler.adapter = func(registry *provider.Registry, model string) (modality.VideoAdapter, error) {
		if _, err := registry.GetVideoAdapter(model); err != nil {
			return nil, err
		}
		return g.provider, nil
	}

	discard := slog.New(slog.DiscardHandler)
	engine := gin.New()
	engine.Use(
		middleware.Recovery(discard),
		func(c *gin.Context) {
			middleware.SetRequestID(c, "request")
			middleware.SetAuthContext(c, g.auth)
			middleware.SetRuntimeSnapshot(c, g.holder.Current())
			defer func() {
				g.mu.Lock()
				defer g.mu.Unlock()
				g.outcome, _ = middleware.GetRequestOutcome(c)
				g.errors = nil
				for _, reported := range c.Errors {
					g.errors = append(g.errors, reported.Err)
				}
			}()
			c.Next()
		},
		middleware.ExecutionScope(g.manager),
		middleware.Budget(g.holder, nil, g.metrics, nil, discard, g.budget),
	)
	engine.POST("/v1/videos", middleware.Idempotency(g.holder, nil, g.metrics, "/v1/videos", g.keys), httputil.Handle(handler.Create))
	engine.GET("/v1/videos/:id", httputil.Handle(handler.Get))
	engine.DELETE("/v1/videos/:id", httputil.Handle(handler.Cancel))
	engine.GET("/v1/videos/:id/content", httputil.Handle(handler.Content))
	g.engine = contracttest.Handler(t, engine)
	return g
}

// evaluation makes a gateway without a database.
func evaluation(cfg *config.Config, deps *Deps) {
	cfg.Auth.Mode = config.AuthModeStatic
	deps.Jobs = nil
}

func (g *gateway) send(ctx context.Context, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	for i := 0; i < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response := httptest.NewRecorder()
	g.engine.ServeHTTP(response, request)
	return response
}

// create submits a job with an idempotency key.
func (g *gateway) create(body, key string) *httptest.ResponseRecorder {
	return g.send(g.t.Context(), http.MethodPost, "/v1/videos", body, "Content-Type", "application/json", "Idempotency-Key", key)
}

// started submits a job that the provider accepts, and returns its identifier.
func (g *gateway) started() string {
	g.t.Helper()
	response := g.create(request, "key-"+time.Now().String())
	job := decode[modality.VideoJob](g.t, response, http.StatusOK)
	return job.JobID
}

func (g *gateway) get(id string) *httptest.ResponseRecorder {
	return g.send(g.t.Context(), http.MethodGet, "/v1/videos/"+id, "")
}

func (g *gateway) cancel(id string) *httptest.ResponseRecorder {
	return g.send(g.t.Context(), http.MethodDelete, "/v1/videos/"+id, "")
}

func (g *gateway) content(id string) *httptest.ResponseRecorder {
	return g.send(g.t.Context(), http.MethodGet, "/v1/videos/"+id+"/content", "")
}

func (g *gateway) reported() middleware.RequestOutcome {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.outcome
}

func (g *gateway) providerErrors(kind string) bool {
	response := httptest.NewRecorder()
	g.metrics.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	return strings.Contains(response.Body.String(), `polaris_provider_errors_total{error_type="`+kind+`",provider="replicate"}`)
}

func decode[T any](t *testing.T, response *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var document T
	if response.Code != status {
		t.Fatalf("status = %d, want %d: %s", response.Code, status, response.Body)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatalf("%v: %s", err, response.Body)
	}
	return document
}

func wantError(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	document := decode[apierror.ErrorEnvelope](t, response, status)
	if document.Error.Code != code {
		t.Fatalf("code = %q, want %q: %s", document.Error.Code, code, response.Body)
	}
}

// perSecond is the price of a second of video, which sound doubles.
type perSecond struct{ unknown bool }

func (p perSecond) Estimate(request pricing.EstimateRequest) pricing.EstimateResult {
	if p.unknown {
		return pricing.EstimateResult{Source: pricing.SourceMissing}
	}
	nanos := int64(request.VideoSeconds * 100)
	if request.VideoWithAudio {
		nanos *= 2
	}
	if request.VideoResolution == "720p" {
		nanos *= 10
	}
	return pricing.EstimateResult{TotalNanos: nanos, Source: pricing.SourceTable}
}

func (perSecond) Lookup(string) (pricing.Entry, bool) { return pricing.Entry{}, true }

// fakeProvider accepts every job and does what the test says about it.
type fakeProvider struct {
	generate func(context.Context, *modality.VideoRequest) (*modality.VideoJob, error)
	status   func(context.Context) (*modality.VideoStatus, error)
	stop     func(context.Context) error
	download func(context.Context, *modality.VideoStatus) (*modality.VideoAsset, error)

	mu    sync.Mutex
	calls []string
}

func (p *fakeProvider) called(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, name)
}

func (p *fakeProvider) count(name string) (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, call := range p.calls {
		if call == name {
			n++
		}
	}
	return n
}

func (p *fakeProvider) Generate(ctx context.Context, req *modality.VideoRequest) (*modality.VideoJob, error) {
	p.called("generate " + req.Model)
	if p.generate != nil {
		return p.generate(ctx, req)
	}
	return &modality.VideoJob{JobID: "theirs", Status: "queued", EstimatedTime: 30, Model: "what they call it"}, exchange(ctx, http.StatusCreated)
}

func (p *fakeProvider) GetStatus(ctx context.Context, id string) (*modality.VideoStatus, error) {
	p.called("status " + id)
	if p.status != nil {
		return p.status(ctx)
	}
	return &modality.VideoStatus{JobID: id, Status: modality.VideoProcessing, Progress: 0.5, CreatedAt: 7}, nil
}

func (p *fakeProvider) Cancel(ctx context.Context, id string) error {
	p.called("cancel " + id)
	if p.stop != nil {
		return p.stop(ctx)
	}
	return nil
}

func (p *fakeProvider) Download(ctx context.Context, id string, status *modality.VideoStatus) (*modality.VideoAsset, error) {
	p.called("download " + id)
	if p.download != nil {
		return p.download(ctx, status)
	}
	return &modality.VideoAsset{Body: io.NopCloser(strings.NewReader("a video")), ContentLength: 7, ContentType: "video/mp4"}, nil
}

// says makes the provider report a status.
func (p *fakeProvider) says(status modality.VideoStatus) {
	p.status = func(context.Context) (*modality.VideoStatus, error) {
		reported := status
		reported.JobID = "theirs"
		return &reported, nil
	}
}

const (
	unreachable = 0
	brokenOff   = -1 // the connection breaks before an answer
)

// exchange is one HTTP request to the provider that gets an answer with the given
// status, and returns the error for it.
func exchange(ctx context.Context, status int) error {
	attempt, err := execution.Begin(ctx, "replicate")
	if err != nil {
		return apierror.ProviderTransportError(err, "Replicate")
	}
	defer attempt.Finish()
	switch status {
	case unreachable:
		err = errors.New("connection refused")
		attempt.FailUnreachable(err)
		return apierror.ProviderTransportError(err, "Replicate")
	case brokenOff:
		attempt.Fail(io.ErrUnexpectedEOF)
		return apierror.ProviderTransportError(io.ErrUnexpectedEOF, "Replicate")
	}
	attempt.Responded(status)
	if status >= http.StatusMultipleChoices {
		return apierror.ProviderAPIError("Replicate", status, apierror.ProviderErrorDetails{Message: "The provider says no."})
	}
	return nil
}

// fakeJobs keeps records as the database does. A method in fail does not work.
type fakeJobs struct {
	mu     sync.Mutex
	jobs   map[string]*jobs.Job
	marked bool
	fail   map[string]error
	during func(method string) // before a method, without the lock
}

func (f *fakeJobs) begin(ctx context.Context, method string) error {
	if f.during != nil {
		f.during(method)
	}
	f.mu.Lock()
	return errors.Join(ctx.Err(), f.fail[method])
}

func (f *fakeJobs) find(projectID, jobID string) (*jobs.Job, error) {
	if job := f.jobs[jobID]; job != nil && job.TenantID == projectID {
		return job, nil
	}
	return nil, jobs.ErrNotFound
}

func (f *fakeJobs) move(job *jobs.Job, state jobs.JobState, code, message string) error {
	if !jobs.CanTransition(job.State, state) {
		return jobs.ErrInvalidTransition
	}
	now := time.Now()
	job.State, job.ErrorCode, job.ErrorMessage, job.CompletedAt = state, code, message, &now
	return nil
}

func (f *fakeJobs) BeginInline(ctx context.Context, job jobs.Job, task jobs.Task, worker string, lease time.Duration) (jobs.Lease, jobs.Job, error) {
	defer f.mu.Unlock()
	if err := f.begin(ctx, "BeginInline"); err != nil {
		return jobs.Lease{}, jobs.Job{}, err
	}
	if !strings.HasPrefix(worker, "gateway-") || lease <= submitTime || task.RecoveryPolicy != jobs.RecoveryIndeterminate || task.JobID != job.ID || task.TenantID != job.TenantID {
		return jobs.Lease{}, jobs.Job{}, errors.New("this task could be submitted twice")
	}
	job.State, job.CreatedAt = jobs.JobRunning, time.Now()
	f.jobs[job.ID] = &job
	return jobs.Lease{Task: task}, job, nil
}

func (f *fakeJobs) MarkDispatched(ctx context.Context, _ jobs.Lease) error {
	defer f.mu.Unlock()
	if err := f.begin(ctx, "MarkDispatched"); err != nil {
		return err
	}
	f.marked = true
	return nil
}

func (f *fakeJobs) Complete(ctx context.Context, command jobs.CompleteCommand) (jobs.Job, error) {
	defer f.mu.Unlock()
	if err := f.begin(ctx, "Complete"); err != nil {
		return jobs.Job{}, err
	}
	job, err := f.find(command.Lease.TenantID, command.Lease.JobID)
	if err != nil {
		return jobs.Job{}, err
	}
	if command.JobTarget == "" {
		job.ResultPayload = command.ResultPayload
		return *job, nil
	}
	return *job, f.move(job, command.JobTarget, command.ErrorCode, command.ErrorMessage)
}

func (f *fakeJobs) Get(ctx context.Context, projectID, jobID string) (jobs.Job, error) {
	defer f.mu.Unlock()
	if err := f.begin(ctx, "Get"); err != nil {
		return jobs.Job{}, err
	}
	job, err := f.find(projectID, jobID)
	if err != nil {
		return jobs.Job{}, err
	}
	return *job, nil
}

func (f *fakeJobs) RequestCancellation(ctx context.Context, projectID, jobID string) (jobs.Job, error) {
	defer f.mu.Unlock()
	if err := f.begin(ctx, "RequestCancellation"); err != nil {
		return jobs.Job{}, err
	}
	job, err := f.find(projectID, jobID)
	if err != nil {
		return jobs.Job{}, err
	}
	if now := time.Now(); !job.State.Terminal() {
		job.CancelRequestedAt = &now
	}
	return *job, nil
}

func (f *fakeJobs) Finish(ctx context.Context, projectID, jobID string, outcome jobs.Outcome) (jobs.Job, error) {
	defer f.mu.Unlock()
	if err := f.begin(ctx, "Finish"); err != nil {
		return jobs.Job{}, err
	}
	job, err := f.find(projectID, jobID)
	if err != nil {
		return jobs.Job{}, err
	}
	if !job.State.Terminal() {
		err = f.move(job, outcome.State, outcome.ErrorCode, outcome.ErrorMessage)
	}
	return *job, err
}

// only returns the one job that there is.
func (f *fakeJobs) only(t *testing.T) jobs.Job {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.jobs) != 1 {
		t.Fatalf("there are %d jobs, want 1", len(f.jobs))
	}
	for _, job := range f.jobs {
		return *job
	}
	return jobs.Job{}
}

// change changes the record of a job behind the gateway's back.
func (f *fakeJobs) change(id string, change func(*jobs.Job)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.jobs[strings.TrimPrefix(id, idPrefix)])
}

type fakeBudget struct {
	mu                sync.Mutex
	reserved, settled []int64
	refusal, unmarked error
}

func (*fakeBudget) HasActivePolicy(context.Context, string, string) (bool, error) { return true, nil }

func (b *fakeBudget) Reserve(_ context.Context, command budget.ReserveCommand) (budget.Reservation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reserved = append(b.reserved, command.AmountNanos)
	return budget.Reservation{ID: "hold", RequestedNanos: command.AmountNanos}, b.refusal
}

func (b *fakeBudget) MarkDispatched(ctx context.Context, _, _ string) (budget.Reservation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return budget.Reservation{ID: "hold"}, errors.Join(ctx.Err(), b.unmarked)
}

func (b *fakeBudget) Settle(_ context.Context, _, _ string, nanos int64) (budget.Reservation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settled = append(b.settled, nanos)
	return budget.Reservation{}, nil
}

func (*fakeBudget) Release(context.Context, string, string) (budget.Reservation, error) {
	return budget.Reservation{}, nil
}

// spent returns what the requests have cost so far.
func (b *fakeBudget) spent() (nanos int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, amount := range b.settled {
		nanos += amount
	}
	return nanos
}

// fakeKeys keeps idempotency keys as the database does.
type fakeKeys struct {
	mu       sync.Mutex
	claims   map[string]*idempotency.Claim // by key
	unmarked error
}

func (f *fakeKeys) Claim(_ context.Context, command idempotency.ClaimCommand) (idempotency.Claim, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if claim := f.claims[command.Key]; claim != nil {
		return *claim, nil
	}
	claim := idempotency.Claim{Outcome: idempotency.OutcomeAcquired, Record: idempotency.Record{ID: command.Key, ProjectID: command.ProjectID, Operation: command.Operation}}
	f.claims[command.Key] = &idempotency.Claim{Outcome: idempotency.OutcomeInProgress, Record: claim.Record}
	return claim, nil
}

func (f *fakeKeys) MarkDispatched(ctx context.Context, _ idempotency.Claim) error {
	return errors.Join(ctx.Err(), f.unmarked)
}

func (f *fakeKeys) Complete(_ context.Context, claim idempotency.Claim, result idempotency.Result) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims[claim.Record.ID].Outcome, f.claims[claim.Record.ID].Record.Result = idempotency.OutcomeReplay, &result
	return nil
}

func (f *fakeKeys) MarkIndeterminate(_ context.Context, claim idempotency.Claim, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims[claim.Record.ID].Outcome = idempotency.OutcomeIndeterminate
	return nil
}

func (f *fakeKeys) Release(_ context.Context, claim idempotency.Claim) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.claims, claim.Record.ID)
	return nil
}

// state tells what a request with the key would find.
func (f *fakeKeys) state(key string) idempotency.Outcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	if claim := f.claims[key]; claim != nil {
		return claim.Outcome
	}
	return ""
}

// swap replaces the configuration while the gateway runs.
func swap(t *testing.T, g *gateway, cfg *config.Config) {
	t.Helper()
	registry, _, err := provider.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.holder.SwapWithPricing(cfg, registry, perSecond{})
}
