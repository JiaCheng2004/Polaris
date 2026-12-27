package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/durable/jobs"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/gateway"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/gin-gonic/gin"
)

const (
	chatModel  = "openai/gpt-6-luna"
	videoModel = "replicate/google/veo-3.1"
	videoBody  = `{"model":"replicate/google/veo-3.1","prompt":"A skyline","duration":4,"resolution":"720p"}`
	largeLimit = 100_000_000_000
)

// gatewayFixture is the engine of a production gateway on PostgreSQL. Its providers answer
// every chat with one token for one token, and accept every video.
type gatewayFixture struct {
	*controlPlaneFixture
	engine   http.Handler
	requests *store.AsyncRequestLogger
	audit    *store.AsyncAuditLogger
	secret   string                           // an API key that permits everything
	calls    atomic.Int64                     // of the providers, for chats and videos
	instead  atomic.Pointer[http.HandlerFunc] // answers these calls if it is set
}

func newGatewayFixture(t *testing.T) *gatewayFixture {
	t.Helper()
	gin.SetMode(gin.ReleaseMode)
	fixture := &gatewayFixture{controlPlaneFixture: newControlPlaneFixture(t)}
	fixture.secret = fixture.mustCreateAPIKey(t,
		seedServiceAccount(t, fixture.pool, fixture.tenant, identity.AllActions()...), identity.AllActions()...).Plaintext
	upstream := httptest.NewServer(http.HandlerFunc(fixture.provide))
	t.Cleanup(upstream.Close)

	cfg := config.Default()
	cfg.Deployment.Profile = config.DeploymentProduction
	cfg.Auth.Mode = config.AuthModeProject
	cfg.Auth.APIKeys.ActivePepperID = testPeppers.ActiveID
	cfg.Auth.APIKeys.Peppers = map[string]string{testPeppers.ActiveID: string(testPeppers.Values[testPeppers.ActiveID])}
	cfg.ControlPlane.Enabled = true
	cfg.ControlPlane.Admission.DefaultReservationNanos = 1_000_000
	cfg.Cache.RateLimit.Enabled = false
	cfg.Security.TokenSigning = config.KeySetConfig{ActiveKeyID: "primary", Keys: map[string]string{"primary": strings.Repeat("k", 32)}}
	cfg.Files.Enabled = true
	cfg.Files.Storage.BlobStore, cfg.Files.Storage.DiskPath, cfg.Files.Storage.InlineMaxBytes = "disk", t.TempDir(), 16
	cfg.Files.Lifecycle.DefaultTTL, cfg.Files.Lifecycle.MaxTTL = 24*time.Hour, 72*time.Hour
	cfg.Files.Lifecycle.ActiveKeyID, cfg.Files.Lifecycle.Keys = "primary", map[string]string{"primary": strings.Repeat("f", 32)}
	cfg.Providers = map[string]config.ProviderConfig{
		"openai": {APIKey: "test", BaseURL: upstream.URL, Timeout: 5 * time.Second, Models: map[string]config.ModelConfig{
			"gpt-6-luna": {
				Modality: modality.ModalityChat, MaxOutputTokens: 128_000, ContextWindow: 400_000,
				Capabilities: []modality.Capability{modality.CapabilityStreaming, modality.CapabilityJSONMode},
			},
		}},
		"replicate": {APIKey: "test", BaseURL: upstream.URL, Timeout: 5 * time.Second, Models: map[string]config.ModelConfig{
			"google/veo-3.1": {
				Modality: modality.ModalityVideo, AllowedDurations: []int{4, 8}, Resolutions: []string{"720p"},
				Capabilities: []modality.Capability{modality.CapabilityTextToVideo},
			},
		}},
	}
	registry, _, err := provider.New(&cfg)
	if err != nil {
		t.Fatal(err)
	}

	budgets, err := budget.New(fixture.pool)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := idempotency.New(fixture.pool)
	if err != nil {
		t.Fatal(err)
	}
	jobStore, err := jobs.New(fixture.pool)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := durablesession.New(fixture.pool, budgets)
	if err != nil {
		t.Fatal(err)
	}
	tables, discard := storeOnPool(t, fixture.pool), slog.New(slog.DiscardHandler)
	fixture.requests = store.NewAsyncRequestLogger(tables, discard, store.LoggerConfig{})
	fixture.audit = store.NewAsyncAuditLogger(tables, discard, store.LoggerConfig{})
	engine, err := gateway.NewEngine(gateway.Dependencies{
		Config: &cfg, Logger: discard, Persistence: gateway.NewProductionPersistence(tables), Cache: cache.NewMemory(),
		Registry: registry, RequestLogger: fixture.requests, AuditLogger: fixture.audit,
		Durable: gateway.Durable{
			Authenticator: &identity.APIKeyAuthenticator{Store: fixture.controlPlane, Peppers: testPeppers},
			Directory:     fixture.controlPlane, Budgets: budgets, Idempotency: keys, Jobs: jobStore, Sessions: sessions,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.engine = contracttest.Handler(t, engine)
	return fixture
}

func (fixture *gatewayFixture) provide(w http.ResponseWriter, request *http.Request) {
	_, _ = io.Copy(io.Discard, request.Body) // so that a client that hangs up is noticed
	w.Header().Set("Content-Type", "application/json")
	if request.Method == http.MethodGet && request.URL.Path == "/models/google/veo-3.1" {
		_, _ = io.WriteString(w, `{"latest_version":{"openapi_schema":{"components":{"schemas":{"Input":{"properties":{"prompt":{},"duration":{},"resolution":{}}}}}}}}`)
		return
	}
	if id, ok := strings.CutPrefix(request.URL.Path, "/predictions/"); ok {
		_, _ = fmt.Fprintf(w, `{"id":%q,"status":"processing"}`, id)
		return
	}
	calls := fixture.calls.Add(1)
	if instead := fixture.instead.Load(); instead != nil {
		(*instead)(w, request)
	} else if strings.HasSuffix(request.URL.Path, "/predictions") {
		_, _ = fmt.Fprintf(w, `{"id":"prediction%d","status":"starting"}`, calls)
	} else {
		answerPong(w)
	}
}

func answerPong(w http.ResponseWriter) {
	_, _ = io.WriteString(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1700000000,"model":"gpt-6-luna","choices":[{"index":0,"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
}

// answers lets the providers answer with the function until it is called with nil.
func (fixture *gatewayFixture) answers(with http.HandlerFunc) {
	if with == nil {
		fixture.instead.Store(nil)
		return
	}
	fixture.instead.Store(&with)
}

type answer struct {
	status int
	header http.Header
	raw    string
	body   map[string]any // if it is an object
}

// field returns the text of a member of the body, such as "polaris.content_url".
func (a answer) field(path string) string {
	var value any = a.body
	for name := range strings.SplitSeq(path, ".") {
		object, _ := value.(map[string]any)
		value = object[name]
	}
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

func (fixture *gatewayFixture) send(ctx context.Context, secret, method, path, key, contentType, body string) answer {
	request := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+secret)
	if body != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response := httptest.NewRecorder()
	fixture.engine.ServeHTTP(response, request)
	result := answer{status: response.Code, header: response.Header(), raw: response.Body.String()}
	_ = json.Unmarshal(response.Body.Bytes(), &result.body)
	return result
}

// as sends a request with another API key. It must be answered with the status.
func (fixture *gatewayFixture) as(t *testing.T, secret string, want int, method, path, key, body string) answer {
	t.Helper()
	result := fixture.send(t.Context(), secret, method, path, key, "application/json", body)
	if result.status != want {
		t.Fatalf("%s %s = %d %s, want %d", method, path, result.status, result.raw, want)
	}
	return result
}

func (fixture *gatewayFixture) must(t *testing.T, want int, method, path, key, body string) answer {
	t.Helper()
	return fixture.as(t, fixture.secret, want, method, path, key, body)
}

func interaction(text string) string {
	return fmt.Sprintf(`{"protocol_version":"v1","model":%q,"input":[{"id":"input_1","type":"message","message":{"role":"user","content":[{"type":"input_text","text":%q}]}}],"output":{"modalities":["text"],"text":{"format":"text"}}}`, chatModel, text)
}

func (fixture *gatewayFixture) chat(t *testing.T, want int) answer {
	t.Helper()
	return fixture.must(t, want, http.MethodPost, "/v1/interactions", "", interaction("ping"))
}

func (fixture *gatewayFixture) video(t *testing.T, want int, key string) answer {
	t.Helper()
	return fixture.must(t, want, http.MethodPost, "/v1/videos", key, videoBody)
}

func budgetBody(name string, limit int64, more string) string {
	return fmt.Sprintf(`{"name":%q,"limit_nanos":"%d","window":"monthly"%s}`, name, limit, more)
}

func (fixture *gatewayFixture) budget(t *testing.T, limit int64) (id string) {
	t.Helper()
	return fixture.must(t, http.StatusCreated, http.MethodPost, "/v1/budgets", "budget", budgetBody("Budget", limit, "")).field("id")
}

// spent returns what the budget shows.
func (fixture *gatewayFixture) spent(t *testing.T) (spent, held int64) {
	t.Helper()
	listed := fixture.must(t, http.StatusOK, http.MethodGet, "/v1/budgets", "", "")
	usage := answer{body: listed.body["data"].([]any)[0].(map[string]any)}
	spent, err := strconv.ParseInt(usage.field("usage.spent_nanos"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	held, err = strconv.ParseInt(usage.field("usage.reserved_nanos"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return spent, held
}

// mustHaveSpent requires that the budget shows this amount, and that nothing is held.
func (fixture *gatewayFixture) mustHaveSpent(t *testing.T, want int64) {
	t.Helper()
	if spent, held := fixture.spent(t); spent != want || held != 0 {
		t.Fatalf("spent %d and held %d, want %d and 0", spent, held, want)
	}
}

func (fixture *gatewayFixture) mustHaveCalled(t *testing.T, want int64) {
	t.Helper()
	if calls := fixture.calls.Load(); calls != want {
		t.Fatalf("provider calls = %d, want %d", calls, want)
	}
}

// chatHold is what the gateway reserved for the largest request so far.
func (fixture *gatewayFixture) chatHold(t *testing.T) int64 {
	t.Helper()
	return queryValue[int64](t, fixture.pool, `SELECT max(requested_nanos) FROM hard_budget_reservations`)
}

func chatCost() int64 {
	return pricing.Default().Estimate(pricing.EstimateRequest{Model: chatModel, InputTokens: 1, OutputTokens: 1}).TotalNanos
}

func videoCost() int64 {
	return pricing.Default().Estimate(pricing.EstimateRequest{Model: videoModel, VideoSeconds: 4, VideoResolution: "720p"}).TotalNanos
}

func TestGatewayBudget(t *testing.T) {
	fixture := newGatewayFixture(t)
	id := fixture.budget(t, largeLimit)
	fixture.chat(t, http.StatusOK)
	fixture.mustHaveSpent(t, chatCost())

	// Lowering the limit keeps what was spent, so the next request does not fit.
	path := "/v1/budgets/" + id
	lowered := fixture.must(t, http.StatusOK, http.MethodPatch, path, "", budgetBody("Lower", chatCost()+1, `,"expected_version":1`))
	if lowered.field("id") != id || lowered.field("version") != "2" {
		t.Fatalf("changed budget = %s", lowered.raw)
	}
	if denied := fixture.chat(t, http.StatusTooManyRequests); denied.field("error.code") != "budget_exceeded" {
		t.Fatalf("request without budget = %s", denied.raw)
	}
	fixture.mustHaveCalled(t, 1)
	fixture.must(t, http.StatusConflict, http.MethodPatch, path, "", budgetBody("Stale", 1, `,"expected_version":1`))
	fixture.must(t, http.StatusOK, http.MethodPatch, path, "", budgetBody("Raised", chatCost()+fixture.chatHold(t), `,"expected_version":2`))
	fixture.chat(t, http.StatusOK)
	fixture.mustHaveSpent(t, 2*chatCost())

	daily := strings.Replace(budgetBody("Daily", largeLimit, `,"expected_version":3`), "monthly", "daily", 1)
	if refused := fixture.must(t, http.StatusBadRequest, http.MethodPatch, path, "", daily); refused.field("error.code") != "budget_window_immutable" {
		t.Fatalf("change of the window = %s", refused.raw)
	}
	fixture.must(t, http.StatusNoContent, http.MethodDelete, path+"?expected_version=3", "", "")
	fixture.chat(t, http.StatusOK)
}

// What a provider refuses costs nothing. What it may have begun costs the whole hold.
func TestGatewayBudgetDuringFailures(t *testing.T) {
	fixture := newGatewayFixture(t)
	fixture.budget(t, largeLimit)
	fails := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, `{"error":{"message":"No."}}`, status) }
	}

	fixture.answers(fails(http.StatusUnauthorized))
	fixture.chat(t, http.StatusBadGateway)
	fixture.mustHaveSpent(t, 0)
	fixture.answers(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"choices":[`) })
	fixture.chat(t, http.StatusBadGateway)
	fixture.mustHaveSpent(t, fixture.chatHold(t))
	fixture.answers(nil)
	fixture.chat(t, http.StatusOK)
	fixture.mustHaveSpent(t, fixture.chatHold(t)+chatCost())
}

// Callers leave at any moment, also during the few statements before a provider is called.
// Neither money nor an idempotency key may stay reserved for them.
func TestGatewayForgetsCallersWhoLeave(t *testing.T) {
	fixture := newGatewayFixture(t)
	fixture.budget(t, largeLimit)
	started := time.Now()
	fixture.video(t, http.StatusOK, "first")
	typical := time.Since(started)
	var callers sync.WaitGroup
	for caller := range 8 {
		callers.Go(func() {
			for request := range 40 {
				ctx, leave := context.WithTimeout(t.Context(), time.Duration(rand.Int64N(int64(2*typical))))
				key := fmt.Sprintf("%d-%d", caller, request)
				fixture.send(ctx, fixture.secret, http.MethodPost, "/v1/interactions", "", "application/json", interaction("ping"))
				fixture.send(ctx, fixture.secret, http.MethodPost, "/v1/videos", key, "application/json", videoBody)
				leave()
			}
		})
	}
	callers.Wait()
	for table, query := range map[string]string{
		"holds": `SELECT count(*) FROM hard_budget_reservations WHERE state = 'held'`,
		"keys":  `SELECT count(*) FROM idempotency_records WHERE state = 'claimed'`,
	} {
		if left := queryValue[int](t, fixture.pool, query); left != 0 {
			t.Errorf("%d %s are left", left, table)
		}
	}
}

func TestGatewayBudgetUnderConcurrency(t *testing.T) {
	fixture := newGatewayFixture(t)
	id := fixture.budget(t, largeLimit)
	fixture.chat(t, http.StatusOK)
	fixture.must(t, http.StatusOK, http.MethodPatch, "/v1/budgets/"+id, "",
		budgetBody("Three", chatCost()+3*fixture.chatHold(t), `,"expected_version":1`))
	entered, leave := make(chan struct{}, 64), make(chan struct{})
	fixture.answers(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-leave
		answerPong(w)
	})

	const count = 24
	statuses := make(chan int, count)
	var requests sync.WaitGroup
	for range count {
		requests.Go(func() {
			statuses <- fixture.send(t.Context(), fixture.secret, http.MethodPost, "/v1/interactions", "", "application/json", interaction("ping")).status
		})
	}
	for running := range 3 {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			close(leave)
			t.Fatalf("%d provider calls run, want 3", running)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if len(entered) != 0 {
		t.Errorf("%d provider calls run although the budget covers three", 3+len(entered))
	}
	close(leave)
	requests.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusOK && status != http.StatusTooManyRequests {
			t.Errorf("unexpected status %d", status)
		}
	}
	fixture.mustHaveSpent(t, fixture.calls.Load()*chatCost())
}

func TestGatewayFailsClosedWithoutDatabase(t *testing.T) {
	fixture := newGatewayFixture(t)
	fixture.chat(t, http.StatusOK)
	fixture.pool.Close()
	if refused := fixture.chat(t, http.StatusServiceUnavailable); refused.field("error.type") != "internal_error" {
		t.Errorf("request without a database = %s", refused.raw)
	}
	fixture.mustHaveCalled(t, 1)
}

func TestGatewayVideo(t *testing.T) {
	fixture := newGatewayFixture(t)
	id := fixture.budget(t, 1)
	fixture.video(t, http.StatusTooManyRequests, "video-1")
	fixture.must(t, http.StatusOK, http.MethodPatch, "/v1/budgets/"+id, "", budgetBody("High", largeLimit, `,"expected_version":1`))

	// The refusal has not used up the key.
	first := fixture.video(t, http.StatusOK, "video-1")
	replayed := fixture.video(t, http.StatusOK, "video-1")
	if replayed.raw != first.raw || replayed.header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay = %s %v, want %s", replayed.raw, replayed.header, first.raw)
	}
	fixture.mustHaveCalled(t, 1)
	fixture.must(t, http.StatusConflict, http.MethodPost, "/v1/videos", "video-1", strings.Replace(videoBody, "skyline", "forest", 1))
	fixture.must(t, http.StatusBadRequest, http.MethodPost, "/v1/videos", "video-2", strings.Replace(videoBody, "720p", "9000p", 1))
	fixture.video(t, http.StatusOK, "video-2")
	fixture.mustHaveCalled(t, 2)
	fixture.mustHaveSpent(t, 2*videoCost())

	// The provider may have accepted this one, so the caller gets a job to look at, and
	// asking again never starts another.
	fixture.answers(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"id":`) })
	unknown := fixture.video(t, http.StatusAccepted, "video-3")
	fixture.answers(nil)
	if again := fixture.video(t, http.StatusAccepted, "video-3"); again.raw != unknown.raw || unknown.field("status") != "indeterminate" {
		t.Fatalf("retry = %s, want %s", again.raw, unknown.raw)
	}
	fixture.mustHaveCalled(t, 3)
	fixture.mustHaveSpent(t, 3*videoCost())

	// It certainly refused this one.
	fixture.answers(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"detail":"No."}`, http.StatusUnprocessableEntity)
	})
	fixture.video(t, http.StatusBadRequest, "video-4")
	fixture.answers(nil)
	fixture.video(t, http.StatusOK, "video-4")
	fixture.mustHaveCalled(t, 5)
	fixture.mustHaveSpent(t, 4*videoCost())
}

// A caller who has lost the connection asks again with the same key, and gets the job of the
// first request.
func TestGatewayVideoOfADisconnectedCaller(t *testing.T) {
	fixture := newGatewayFixture(t)
	fixture.budget(t, largeLimit)
	ctx, disconnect := context.WithCancel(t.Context())
	fixture.answers(func(w http.ResponseWriter, _ *http.Request) {
		disconnect()
		_, _ = io.WriteString(w, `{"id":"prediction1","status":"starting"}`)
	})
	lost := fixture.send(ctx, fixture.secret, http.MethodPost, "/v1/videos", "video-1", "application/json", videoBody)
	fixture.answers(nil)

	again := fixture.video(t, http.StatusOK, "video-1")
	if again.field("job_id") == "" || again.raw != lost.raw {
		t.Fatalf("retry = %s, want %s", again.raw, lost.raw)
	}
	fixture.mustHaveCalled(t, 1)
	fixture.mustHaveSpent(t, videoCost())
	if job := fixture.must(t, http.StatusOK, http.MethodGet, "/v1/videos/"+again.field("job_id"), "", ""); job.field("status") != "processing" {
		t.Errorf("job = %s", job.raw)
	}
}

func TestGatewayFiles(t *testing.T) {
	fixture := newGatewayFixture(t)
	fixture.budget(t, 1)
	upload := func(key, content string) answer {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, err := form.CreateFormFile("file", "notes.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(part, content)
		_ = form.WriteField("purpose", "user_data")
		_ = form.Close()
		result := fixture.send(t.Context(), fixture.secret, http.MethodPost, "/v1/files", key, form.FormDataContentType(), body.String())
		if result.status != http.StatusOK {
			t.Fatalf("upload = %d %s", result.status, result.raw)
		}
		return result
	}
	content := strings.Repeat("content ", 64)
	first, again, other := upload("upload-1", content), upload("upload-1", content), upload("upload-2", content)
	if first.field("id") != again.field("id") || first.field("id") == other.field("id") {
		t.Fatalf("files = %s, %s, %s", first.field("id"), again.field("id"), other.field("id"))
	}
	fixture.mustHaveSpent(t, 0)
	location, err := url.Parse(first.field("polaris.content_url"))
	if err != nil {
		t.Fatal(err)
	}
	if downloaded := fixture.must(t, http.StatusOK, http.MethodGet, location.RequestURI(), "", ""); downloaded.raw != content {
		t.Fatalf("downloaded %d bytes, want %d", len(downloaded.raw), len(content))
	}
	fixture.must(t, http.StatusNoContent, http.MethodDelete, "/v1/files/"+first.field("id"), "", "")
	fixture.must(t, http.StatusNotFound, http.MethodGet, "/v1/files/"+first.field("id"), "", "")
	if listed := fixture.must(t, http.StatusOK, http.MethodGet, "/v1/files", "", ""); strings.Contains(listed.raw, first.field("id")) || !strings.Contains(listed.raw, other.field("id")) {
		t.Errorf("list = %s", listed.raw)
	}
}

// What an administrator grants through the API holds for the requests of others.
func TestGatewayControlPlane(t *testing.T) {
	fixture := newGatewayFixture(t)
	const accountBody = `{"display_name":"worker","roles":["reader"],"actions":["interaction:create","project:read"]}`
	account := fixture.must(t, http.StatusCreated, http.MethodPost, "/v1/service-accounts", "account", accountBody)
	keyBody := fmt.Sprintf(`{"name":"worker key","principal_id":%q}`, account.field("id"))
	created := fixture.must(t, http.StatusCreated, http.MethodPost, "/v1/api-keys", "key", keyBody)
	secret := created.field("key")

	// The answer can be asked for again, although the database holds no readable copy of it.
	repeated := fixture.must(t, http.StatusCreated, http.MethodPost, "/v1/api-keys", "key", keyBody)
	if repeated.raw != created.raw || repeated.header.Get("Idempotency-Replayed") != "true" || repeated.header.Get("Cache-Control") != "no-store" {
		t.Errorf("repeated creation = %s %v, want %s", repeated.raw, repeated.header, created.raw)
	}
	if readable := queryValue[int](t, fixture.pool, `SELECT count(*) FROM idempotency_records WHERE position($1::bytea IN response_body) > 0`, []byte(secret)); readable != 0 {
		t.Error("the key stands in the database")
	}
	if listed := fixture.must(t, http.StatusOK, http.MethodGet, "/v1/api-keys", "", ""); strings.Contains(listed.raw, secret) || !strings.Contains(listed.raw, created.field("id")) {
		t.Errorf("list of keys = %s", listed.raw)
	}

	who := fixture.as(t, secret, http.StatusOK, http.MethodGet, "/v1/auth/me", "", "")
	if who.field("principal_id") != account.field("id") || who.field("project_id") != fixture.projectID {
		t.Errorf("principal = %s", who.raw)
	}
	fixture.as(t, secret, http.StatusOK, http.MethodPost, "/v1/interactions", "", interaction("ping"))
	for _, refused := range [][3]string{
		{http.MethodPost, "/v1/videos", videoBody},
		{http.MethodGet, "/v1/files", ""},
		{http.MethodGet, "/v1/api-keys", ""},
		{http.MethodPost, "/v1/service-accounts", accountBody},
	} {
		if answer := fixture.as(t, secret, http.StatusForbidden, refused[0], refused[1], "refused", refused[2]); answer.field("error.type") != "permission_error" {
			t.Errorf("%v = %s", refused[:2], answer.raw)
		}
	}
	// Nobody can grant more than the account has.
	if refused := fixture.must(t, http.StatusBadRequest, http.MethodPost, "/v1/api-keys", "wider",
		strings.Replace(keyBody, "}", `,"actions":["project:admin"]}`, 1)); refused.field("error.code") != "invalid_grant" {
		t.Errorf("a key with more permissions than its account = %s", refused.raw)
	}

	fixture.must(t, http.StatusNoContent, http.MethodDelete, "/v1/api-keys/"+created.field("id"), "", "")
	fixture.as(t, secret, http.StatusUnauthorized, http.MethodGet, "/v1/auth/me", "", "")
	second := fixture.must(t, http.StatusCreated, http.MethodPost, "/v1/api-keys", "key-2", keyBody).field("key")
	fixture.as(t, second, http.StatusOK, http.MethodGet, "/v1/auth/me", "", "")
	fixture.must(t, http.StatusNoContent, http.MethodDelete, "/v1/service-accounts/"+account.field("id"), "", "")
	fixture.as(t, second, http.StatusUnauthorized, http.MethodGet, "/v1/auth/me", "", "")

	events := fixture.must(t, http.StatusOK, http.MethodGet, "/v1/admin/audit-events?limit=100", "", "")
	var kinds []string
	for _, event := range events.body["data"].([]any) {
		kinds = append(kinds, answer{body: event.(map[string]any)}.field("kind"))
	}
	// The first event is about the key of the fixture.
	if want := []string{"service_account.revoked", "api_key.created", "api_key.revoked", "api_key.created", "service_account.created", "api_key.created"}; !slices.Equal(kinds, want) {
		t.Errorf("audit events = %v, want %v", kinds, want)
	}
	if strings.Contains(events.raw, secret) {
		t.Error("an audit event contains the key")
	}
}

func TestGatewayReportsUsage(t *testing.T) {
	fixture := newGatewayFixture(t)
	fixture.chat(t, http.StatusOK)
	fixture.answers(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "{}", http.StatusTooManyRequests) })
	fixture.chat(t, http.StatusTooManyRequests)
	if err := fixture.requests.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	usage := fixture.must(t, http.StatusOK, http.MethodGet, "/v1/usage?group_by=model", "", "")
	if usage.field("total_requests") != "2" || usage.field("total_tokens") != "2" || usage.field("total_cost_usd") != strconv.FormatFloat(float64(chatCost())/1e9, 'g', -1, 64) {
		t.Errorf("usage = %s, want 2 requests, 2 tokens and %d nanos", usage.raw, chatCost())
	}
	report := fixture.must(t, http.StatusOK, http.MethodGet, "/v1/admin/usage?group_by=status", "", "")
	if report.field("scope") != "project" || report.field("totals.requests") != "2" || report.field("totals.errors") != "1" {
		t.Errorf("report = %s", report.raw)
	}
}

// Every request that the contract describes is understood with the real repositories behind it.
func TestGatewayUnderstandsTheContract(t *testing.T) {
	fixture := newGatewayFixture(t)
	missing := contracttest.SendAll(t, fixture.engine, http.Header{"Authorization": {"Bearer " + fixture.secret}, "Idempotency-Key": {"key"}})
	for _, operation := range missing {
		if !strings.Contains(operation, "virtual_keys") && !strings.Contains(operation, "/v1/keys") && !strings.Contains(operation, "/v1/policies") &&
			!strings.Contains(operation, "/v1/projects") && !strings.Contains(operation, "/v1/tool") && !strings.Contains(operation, "mcp") {
			t.Errorf("a production gateway does not have %s", operation)
		}
	}
}
