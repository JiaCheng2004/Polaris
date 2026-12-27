package conversation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	durablebudget "github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/files"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/JiaCheng2004/Polaris/internal/reliability"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/gin-gonic/gin"
)

// gateway is the handler between the middleware that it relies on and scripted
// providers. OpenAI speaks Chat Completions and Responses, Anthropic speaks Messages,
// and xAI speaks Chat Completions only.
type gateway struct {
	t       *testing.T
	engine  http.Handler
	holder  *gwruntime.Holder
	manager *reliability.Manager
	metrics *metrics.Recorder
	auth    middleware.AuthContext
	budget  *fakeBudget
	files   *fakeFiles

	openai, anthropic, xai *upstream

	mu      sync.Mutex
	outcome middleware.RequestOutcome
	errors  []error
}

const (
	assistant = "assistant" // OpenAI
	claude    = "claude"    // Anthropic
	grok      = "grok"      // xAI

	openaiModel    = "openai/gpt-test"
	anthropicModel = "anthropic/claude-test"
	xaiModel       = "xai/grok-test"
)

func newGateway(t *testing.T, adapt func(*config.Config)) *gateway {
	t.Helper()
	g := &gateway{
		t: t, metrics: metrics.NewRecorder(), auth: middleware.AuthContext{OrganizationID: "org", ProjectID: "project"},
		budget: &fakeBudget{}, files: &fakeFiles{files: map[string]*store.File{}},
		openai: newUpstream(t), anthropic: newUpstream(t), xai: newUpstream(t),
	}
	chat := config.ModelConfig{Modality: modality.ModalityChat, MaxOutputTokens: 4096, Capabilities: []modality.Capability{
		modality.CapabilityStreaming, modality.CapabilityFunctionCalling, modality.CapabilityJSONMode, modality.CapabilityReasoning,
		modality.CapabilityVision, modality.CapabilityPDFInput, modality.CapabilityDocumentInput, modality.CapabilityFileReference,
		modality.CapabilityAudioInput,
	}}
	cfg := config.Default()
	cfg.Providers = map[string]config.ProviderConfig{
		"openai": {APIKey: "key", BaseURL: g.openai.URL, Models: map[string]config.ModelConfig{
			"gpt-test": chat, "gpt-judge": chat, "embed-test": {Modality: modality.ModalityEmbed, Dimensions: 2},
		}},
		"anthropic": {APIKey: "key", BaseURL: g.anthropic.URL, Models: map[string]config.ModelConfig{"claude-test": chat}},
		"xai":       {APIKey: "key", BaseURL: g.xai.URL, Models: map[string]config.ModelConfig{"grok-test": chat}},
	}
	cfg.Routing.Aliases = map[string]string{assistant: openaiModel, claude: anthropicModel, grok: xaiModel}
	if adapt != nil {
		adapt(&cfg)
	}
	registry, warnings, err := provider.New(&cfg)
	if err != nil {
		t.Fatalf("%v (%q)", err, warnings)
	}
	holder := gwruntime.NewHolder(&cfg, registry)
	g.holder = holder
	g.manager = reliability.NewManager(reliability.Config{Breaker: reliability.BreakerConfig{MinSamples: 1000}}, g.metrics)
	handler := New(Deps{
		Runtime: holder, Metrics: g.metrics,
		Cache: cache.NewMemory(), Files: g.files, Reliability: g.manager,
	})

	engine := gin.New()
	engine.Use(
		func(c *gin.Context) {
			middleware.SetRequestID(c, "req")
			middleware.SetAuthContext(c, g.auth)
			middleware.SetRuntimeSnapshot(c, holder.Current())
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
		middleware.Budget(holder, nil, g.metrics, nil, slog.New(slog.DiscardHandler), g.budget),
	)
	for path, method := range map[string]httputil.Handler{
		"/v1/chat/completions": handler.Chat, "/v1/responses": handler.Responses, "/v1/messages": handler.Messages,
		"/v1/interactions": handler.Interactions, "/v1/tokens/count": handler.CountTokens, "/v1/admin/cache/purge": handler.PurgeSemanticCache,
	} {
		engine.POST(path, httputil.Handle(method))
	}
	g.engine = contracttest.Handler(t, engine)
	return g
}

// perToken is the price in USD of every token of every model.
type perToken float64

func (price perToken) Estimate(request pricing.EstimateRequest) pricing.EstimateResult {
	cost := float64(price) * float64(request.InputTokens+request.OutputTokens)
	return pricing.EstimateResult{TotalUSD: cost, TotalNanos: int64(cost * 1e9), Source: pricing.SourceTable}
}

func (price perToken) Lookup(string) (pricing.Entry, bool) { return pricing.Entry{}, true }

func (g *gateway) prices(prices pricing.Estimator) { g.holder.SwapPricing(prices) }

// post sends a request. Headers are given as name and value in turn.
func (g *gateway) post(path, body string, headers ...string) *httptest.ResponseRecorder {
	return g.send(g.t.Context(), path, body, headers...)
}

func (g *gateway) send(ctx context.Context, path, body string, headers ...string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response := httptest.NewRecorder()
	g.engine.ServeHTTP(response, request)
	return response
}

// reported returns what the handler told the middleware about the last request.
func (g *gateway) reported() middleware.RequestOutcome {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.outcome
}

func (g *gateway) wantCalls(openai, anthropic, xai int) {
	g.t.Helper()
	if a, b, c := len(g.openai.calls()), len(g.anthropic.calls()), len(g.xai.calls()); a != openai || b != anthropic || c != xai {
		g.t.Errorf("calls to OpenAI, Anthropic, xAI = %d, %d, %d, want %d, %d, %d", a, b, c, openai, anthropic, xai)
	}
}

// fallback makes targets the fallbacks of a model.
func fallback(from string, to ...string) func(*config.Config) {
	return func(cfg *config.Config) {
		cfg.Routing.Fallbacks = append(cfg.Routing.Fallbacks, config.FallbackRule{From: from, To: to})
	}
}

// upstream is a provider that answers according to a script and keeps what it gets.
type upstream struct {
	*httptest.Server
	mu       sync.Mutex
	scripts  []http.HandlerFunc // one per call; the last one stays
	received []exchange
}

type exchange struct {
	path   string
	header http.Header
	raw    string
	body   map[string]any
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got := exchange{path: r.URL.Path, header: r.Header, raw: string(raw)}
		_ = json.Unmarshal(raw, &got.body)
		u.mu.Lock()
		u.received = append(u.received, got)
		script := fails(http.StatusTeapot, "nobody expected a call")
		if len(u.scripts) > 0 {
			script = u.scripts[0]
		}
		if len(u.scripts) > 1 {
			u.scripts = u.scripts[1:]
		}
		u.mu.Unlock()
		script(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) answers(scripts ...http.HandlerFunc) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.scripts, u.received = scripts, nil
}

func (u *upstream) calls() []exchange {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.received
}

func (u *upstream) last(t *testing.T) exchange {
	t.Helper()
	calls := u.calls()
	if len(calls) == 0 {
		t.Fatal("the provider was not called")
	}
	return calls[len(calls)-1]
}

func fails(status int, message string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":{"message":%q,"type":"some_error"}}`, message)
	}
}

func sends(document string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, document)
	}
}

// streams sends events, each given as its data, or as its name, a space and its data.
func streams(events ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range events {
			if name, data, ok := strings.Cut(event, " {"); ok && !strings.HasPrefix(event, "{") {
				_, _ = fmt.Fprintf(w, "event: %s\ndata: {%s\n\n", name, data)
			} else {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
			}
			w.(http.Flusher).Flush()
		}
	}
}

// then plays one script after the other for the same call.
func then(scripts ...http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for _, script := range scripts {
			script(w, r)
		}
	}
}

// waits holds the answer back until the caller gives up or the time is over.
func waits(limit time.Duration) http.HandlerFunc {
	return func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(limit):
		}
	}
}

const (
	completionUsage = `{"prompt_tokens":9,"completion_tokens":3,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":4},"completion_tokens_details":{"reasoning_tokens":1}}`
	callChoice      = `{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"look","arguments":"{\"q\":1}"}}]},"finish_reason":"tool_calls"}`
)

// completion answers in the format of the API that is called.
func completion(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/responses" {
			sends(openaiResponseDocument("completed", text))(w, r)
			return
		}
		completionOf(fmt.Sprintf(`{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}`, text))(w, r)
	}
}

func completionOf(choice string) http.HandlerFunc {
	return sends(`{"id":"up_1","object":"chat.completion","created":5,"model":"upstream","choices":[` + choice + `],"usage":` + completionUsage + `}`)
}

func chatFrame(delta string) string {
	return `{"id":"up_1","object":"chat.completion.chunk","created":5,"model":"upstream","choices":[{"index":0,"delta":` + delta + `,"finish_reason":null}]}`
}

const (
	stopFrame  = `{"id":"up_1","object":"chat.completion.chunk","created":5,"model":"upstream","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	usageFrame = `{"id":"up_1","object":"chat.completion.chunk","created":5,"model":"upstream","choices":[],"usage":` + completionUsage + `}`
)

// completionStream streams an answer in the given pieces.
func completionStream(pieces ...string) http.HandlerFunc {
	return streams(append(chatPieces(pieces...), stopFrame, usageFrame, "[DONE]")...)
}

func chatPieces(pieces ...string) []string {
	frames := []string{chatFrame(`{"role":"assistant","content":""}`)}
	for _, piece := range pieces {
		frames = append(frames, chatFrame(fmt.Sprintf(`{"content":%q}`, piece)))
	}
	return frames
}

const anthropicUsage = `{"input_tokens":5,"output_tokens":3,"cache_read_input_tokens":4}`

func anthropicMessageOf(text string) http.HandlerFunc {
	return sends(fmt.Sprintf(`{"id":"msg_up","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":%q}],"stop_reason":"end_turn","stop_sequence":null,"usage":%s}`, text, anthropicUsage))
}

func anthropicStream(text string) http.HandlerFunc {
	return streams(
		`message_start {"type":"message_start","message":{"id":"msg_up","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"usage":{"input_tokens":5,"cache_read_input_tokens":4,"output_tokens":1}}}`,
		`content_block_start {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`ping {"type":"ping"}`,
		fmt.Sprintf(`content_block_delta {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text),
		`content_block_stop {"type":"content_block_stop","index":0}`,
		`message_delta {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":3}}`,
		`message_stop {"type":"message_stop"}`,
	)
}

const responsesUsage = `{"input_tokens":9,"input_tokens_details":{"cached_tokens":4},"output_tokens":3,"output_tokens_details":{"reasoning_tokens":1},"total_tokens":12}`

func openaiResponseDocument(status, text string) string {
	return fmt.Sprintf(`{"id":"resp_up","object":"response","created_at":5,"status":%q,"model":"gpt-test","output":[{"id":"msg_up","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":%q,"annotations":[]}]}],"usage":%s}`, status, text, responsesUsage)
}

func responsesStream(text string) http.HandlerFunc {
	return streams(
		`response.created {"type":"response.created","sequence_number":0,"response":{"id":"resp_up","object":"response","created_at":5,"status":"in_progress","model":"gpt-test","output":[]}}`,
		fmt.Sprintf(`response.output_text.delta {"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_up","output_index":0,"content_index":0,"delta":%q}`, text),
		`response.completed {"type":"response.completed","sequence_number":2,"response":`+openaiResponseDocument("completed", text)+`}`,
	)
}

// document decodes an answer and checks its status.
func document(t *testing.T, response *httptest.ResponseRecorder, status int) map[string]any {
	t.Helper()
	if response.Code != status {
		t.Fatalf("status = %d, want %d: %s", response.Code, status, response.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("%v in %s", err, response.Body)
	}
	return body
}

// at follows a path of member names and positions through a document.
func at(document any, path ...any) any {
	for _, step := range path {
		switch step := step.(type) {
		case string:
			object, _ := document.(map[string]any)
			document = object[step]
		case int:
			list, _ := document.([]any)
			if step >= len(list) {
				return nil
			}
			document = list[step]
		}
	}
	return document
}

func wantRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string) map[string]any {
	t.Helper()
	body := document(t, response, status)
	if got := at(body, "error", "code"); got != code {
		t.Fatalf("code = %v, want %s: %s", got, code, response.Body)
	}
	return body["error"].(map[string]any)
}

// fakeBudget is a hard budget that keeps what it is told.
type fakeBudget struct {
	mu                   sync.Mutex
	reserved, settled    []int64
	dispatched, released int
	refusal, undispatch  error
}

func (b *fakeBudget) HasActivePolicy(context.Context, string, string) (bool, error) { return true, nil }

func (b *fakeBudget) Reserve(_ context.Context, command durablebudget.ReserveCommand) (durablebudget.Reservation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reserved = append(b.reserved, command.AmountNanos)
	return durablebudget.Reservation{ID: "hold", RequestedNanos: command.AmountNanos}, b.refusal
}

func (b *fakeBudget) MarkDispatched(context.Context, string, string) (durablebudget.Reservation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dispatched++
	return durablebudget.Reservation{ID: "hold"}, b.undispatch
}

func (b *fakeBudget) Settle(_ context.Context, _, _ string, nanos int64) (durablebudget.Reservation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settled = append(b.settled, nanos)
	return durablebudget.Reservation{}, nil
}

func (b *fakeBudget) Release(context.Context, string, string) (durablebudget.Reservation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.released++
	return durablebudget.Reservation{}, nil
}

// fakeFiles holds uploaded files and the copies that providers have of them.
type fakeFiles struct {
	files.ResolverStore
	mu      sync.Mutex
	files   map[string]*store.File
	handles []store.FileProviderHandle
	reading func() // called before a file is read
}

func (f *fakeFiles) add(id, project, mediaType, content string) {
	digest := sha256.Sum256([]byte(content))
	f.files[id] = &store.File{
		PolarisID: id, ProjectID: project, MimeType: mediaType, OriginalFilename: "name", Purpose: "user_data",
		Size: int64(len(content)), Sha256: hex.EncodeToString(digest[:]), InlineBytes: []byte(content), HasInlineBytes: true,
	}
}

func (f *fakeFiles) GetFileForProject(ctx context.Context, id, project string) (*store.File, error) {
	if f.reading != nil {
		f.reading()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if file := f.files[id]; file != nil && file.ProjectID == project {
		return file, nil
	}
	return nil, store.ErrNotFound
}

func (f *fakeFiles) GetFileMetadataForProject(ctx context.Context, id, project string) (*store.File, error) {
	return f.GetFileForProject(ctx, id, project)
}

func (f *fakeFiles) ListFileProviderHandles(context.Context, string) ([]store.FileProviderHandle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.handles, nil
}

func (f *fakeFiles) ClaimFileProviderMaterialization(context.Context, store.FileProviderMaterializationClaim, time.Time) error {
	return nil
}

func (f *fakeFiles) RenewFileProviderMaterialization(context.Context, string, string, string, time.Time) error {
	return nil
}

func (f *fakeFiles) ReleaseFileProviderMaterialization(context.Context, string, string, string) error {
	return nil
}

func (f *fakeFiles) CommitFileProviderMaterialization(_ context.Context, _ string, handle store.FileProviderHandle, _ time.Time) (store.FileProviderMaterializationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handles = append(f.handles, handle)
	return store.FileProviderMaterializationResult{Winner: &handle, CandidateWon: true}, nil
}
