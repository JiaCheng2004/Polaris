package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	durablebudget "github.com/JiaCheng2004/Polaris/internal/durable/budget"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/gateway/drain"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/pricing"
	"github.com/JiaCheng2004/Polaris/internal/provider"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.ReleaseMode)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const (
	audioModel         = "openai/realtime-test"
	transcriptionModel = "bytedance/transcription-test"

	// One answer of audioModel costs at most 2 x 1000 tokens of context and 2 x 100
	// tokens of output, at one nano-USD each.
	oneAnswer = 2200
)

// gateway serves sessions on a network in memory, with providers that the test
// plays. Its tests run in a synctest bubble, where time passes only while
// everybody waits.
type gateway struct {
	t        *testing.T
	handler  *Handler
	holder   *gwruntime.Holder
	drainer  *drain.Registry
	metrics  *metrics.Recorder
	sessions *fakeSessions
	budget   *fakeBudget
	auth     middleware.AuthContext
	engine   http.Handler
	network  *network

	audio         *stage[modality.AudioClientEvent, modality.AudioServerEvent]
	transcription *stage[modality.StreamingTranscriptionClientEvent, modality.StreamingTranscriptionServerEvent]

	mu       sync.Mutex
	outcomes []middleware.RequestOutcome
	caller   middleware.AuthContext // of the latest request
	errors   []error
}

func bubble(t *testing.T, test func(t *testing.T)) {
	t.Helper()
	synctest.Test(t, test)
}

func newGateway(t *testing.T, adapt func(*config.Config)) *gateway {
	t.Helper()
	g := &gateway{
		t: t, drainer: drain.NewRegistry(), metrics: metrics.NewRecorder(),
		sessions: &fakeSessions{states: map[string]string{}}, budget: &fakeBudget{limit: 1_000_000}, network: newNetwork(),
		auth: middleware.AuthContext{
			Mode: "project", OrganizationID: "organization", ProjectID: "project", PrincipalID: "principal", KeyID: "key",
		},
		audio:         newStage[modality.AudioClientEvent](t, func(event *modality.AudioServerEvent) *string { return &event.EventID }),
		transcription: newStage[modality.StreamingTranscriptionClientEvent](t, func(event *modality.StreamingTranscriptionServerEvent) *string { return &event.EventID }),
	}
	cfg := config.Default()
	cfg.Auth.Mode = config.AuthModeProject
	cfg.Security.TokenSigning = config.KeySetConfig{ActiveKeyID: "first", Keys: map[string]string{"first": strings.Repeat("k", 32)}}
	cfg.Server.CORS = config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://app.example"}}
	cfg.Providers = map[string]config.ProviderConfig{
		"openai": {APIKey: "key", BaseURL: "https://openai.example/v1", Models: map[string]config.ModelConfig{"realtime-test": {
			Modality:        modality.ModalityAudio,
			Capabilities:    []modality.Capability{modality.CapabilityAudioInput, modality.CapabilityAudioOutput},
			ContextWindow:   1000,
			MaxOutputTokens: 100,
			Voices:          []string{"alloy", "coral"},
			SessionTTL:      5 * time.Minute,
			RealtimeSession: config.AudioRealtimeConfig{Transport: "openai_realtime", Model: "realtime-test", URL: "wss://openai.example/v1/realtime"},
		}}},
		"bytedance": {AppID: "app", SpeechAccessToken: "token", Models: map[string]config.ModelConfig{"transcription-test": {
			Modality: modality.ModalityVoice, Capabilities: []modality.Capability{modality.CapabilityStreaming},
		}}},
	}
	if adapt != nil {
		adapt(&cfg)
	}
	registry, warnings, err := provider.New(&cfg)
	if err != nil || len(warnings) > 0 {
		t.Fatalf("%v (%q)", err, warnings)
	}
	g.holder = gwruntime.NewHolderWithPricing(&cfg, registry, oneNano{})

	g.handler = New(Deps{Runtime: g.holder, Metrics: g.metrics, Sessions: g.sessions, Budgets: g.budget, Drainer: g.drainer})
	spoken, written := audio, transcription
	spoken.connect = func(ctx context.Context, _ *provider.Registry, _ provider.Model, cfg modality.AudioSessionConfig) (conversation[modality.AudioClientEvent, modality.AudioServerEvent], error) {
		return g.audio.open(ctx, cfg)
	}
	written.connect = func(ctx context.Context, _ *provider.Registry, _ provider.Model, cfg modality.StreamingTranscriptionSessionConfig) (conversation[modality.StreamingTranscriptionClientEvent, modality.StreamingTranscriptionServerEvent], error) {
		return g.transcription.open(ctx, cfg)
	}
	engine := gin.New()
	engine.Use(
		g.observe,
		func(c *gin.Context) {
			middleware.SetRequestID(c, "req")
			middleware.SetRuntimeSnapshot(c, g.holder.Current())
			if c.Request.Method == http.MethodPost { // The sockets know their caller from the secret.
				middleware.SetAuthContext(c, g.auth)
			}
		},
		middleware.ExecutionScope(nil),
		middleware.Budget(g.holder, nil, g.metrics, nil, slog.Default(), g.budget),
	)
	engine.POST("/v1/realtime/sessions", httputil.Handle(g.handler.CreateAudio))
	engine.POST("/v1/audio/transcriptions/stream", httputil.Handle(g.handler.CreateTranscription))
	engine.GET("/v1/realtime/sessions/:id/ws", httputil.Handle(func(c *gin.Context) error { return connect(g.handler, &spoken, c) }))
	engine.GET("/v1/audio/transcriptions/stream/:id/ws", httputil.Handle(func(c *gin.Context) error { return connect(g.handler, &written, c) }))
	g.engine = contracttest.Handler(t, engine)

	server := &http.Server{Handler: g.engine, ReadHeaderTimeout: time.Minute, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, 0)}
	go func() { _ = server.Serve(g.network) }()
	t.Cleanup(func() {
		g.drainer.Drain(context.Background())
		_ = server.Close()
	})
	return g
}

// observe keeps what a request leaves behind for the middleware.
func (g *gateway) observe(c *gin.Context) {
	defer func() {
		problem := recover()
		g.mu.Lock()
		defer g.mu.Unlock()
		outcome, _ := middleware.GetRequestOutcome(c)
		g.outcomes = append(g.outcomes, outcome)
		g.caller = middleware.GetAuthContext(c)
		for _, reported := range c.Errors {
			g.errors = append(g.errors, reported.Err)
		}
		if problem != nil {
			g.errors = append(g.errors, fmt.Errorf("panic: %v", problem))
		}
	}()
	c.Next()
}

// finished waits for the last request to end and returns its outcome.
func (g *gateway) finished() middleware.RequestOutcome {
	g.t.Helper()
	synctest.Wait()
	for wait := time.Now().Add(time.Minute); g.drainer.Sessions() > 0; synctest.Wait() {
		if time.Now().After(wait) {
			g.t.Fatal("the session goes on")
		}
		time.Sleep(time.Second)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.outcomes[len(g.outcomes)-1]
}

func (g *gateway) assertMetric(line string) {
	g.t.Helper()
	response := httptest.NewRecorder()
	g.metrics.Handler().ServeHTTP(response, httptest.NewRequestWithContext(g.t.Context(), http.MethodGet, "/metrics", nil))
	if !strings.Contains(response.Body.String(), line+"\n") {
		g.t.Errorf("no metric %s", line)
	}
}

// create asks for a session.
func (g *gateway) create(path, body string) (modality.AudioSessionDescriptor, *httptest.ResponseRecorder) {
	g.t.Helper()
	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(g.t.Context(), http.MethodPost, path, strings.NewReader(body))
	g.engine.ServeHTTP(response, request)
	var session modality.AudioSessionDescriptor
	if response.Code == http.StatusOK {
		if err := json.Unmarshal(response.Body.Bytes(), &session); err != nil {
			g.t.Fatal(err)
		}
	}
	return session, response
}

func (g *gateway) mustCreate(path, body string) modality.AudioSessionDescriptor {
	g.t.Helper()
	session, response := g.create(path, body)
	if response.Code != http.StatusOK {
		g.t.Fatalf("create = %d %s", response.Code, response.Body)
	}
	return session
}

// talk creates a spoken conversation and connects to it.
func (g *gateway) talk() *client[modality.AudioClientEvent, modality.AudioServerEvent] {
	g.t.Helper()
	session := g.mustCreate("/v1/realtime/sessions", `{"model":"openai/realtime-test"}`)
	return join[modality.AudioClientEvent, modality.AudioServerEvent](g, session)
}

// dial opens the socket of a session. Headers are given as name and value in turn.
func (g *gateway) dial(session modality.AudioSessionDescriptor, headers ...string) (*websocket.Conn, *http.Response, error) {
	header := http.Header{"Authorization": {"Bearer " + session.ClientSecret}}
	for i := 0; i < len(headers); i += 2 {
		header.Set(headers[i], headers[i+1])
	}
	dialer := websocket.Dialer{NetDialContext: g.network.dial}
	return dialer.DialContext(g.t.Context(), "ws://polaris"+session.WebSocketURL, header)
}

// refused expects that a session cannot be opened.
func (g *gateway) refused(session modality.AudioSessionDescriptor, status int, code string, headers ...string) {
	g.t.Helper()
	conn, response, err := g.dial(session, headers...)
	if err == nil {
		_ = conn.Close()
		g.t.Fatal("the session was opened")
	}
	if !errors.Is(err, websocket.ErrBadHandshake) {
		g.t.Fatal(err)
	}
	g.assertRefusal(response.StatusCode, readError(g.t, json.NewDecoder(response.Body)), status, code)
	_ = response.Body.Close()
}

func (g *gateway) assertRefusal(status int, body apierror.ErrorBody, wantStatus int, wantCode string) {
	g.t.Helper()
	if status != wantStatus || body.Code != wantCode {
		g.t.Fatalf("answer = %d %+v, want %d %s", status, body, wantStatus, wantCode)
	}
}

func readError(t *testing.T, decoder *json.Decoder) apierror.ErrorBody {
	t.Helper()
	var envelope apierror.ErrorEnvelope
	if err := decoder.Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Error
}

// client is the client's end of a socket. It reads all the time, as it should.
type client[In, Out any] struct {
	t      *testing.T
	conn   *websocket.Conn
	mute   atomic.Bool // stops answering pings
	events chan Out
	end    error // valid once events is closed
}

func join[In, Out any](g *gateway, session modality.AudioSessionDescriptor) *client[In, Out] {
	g.t.Helper()
	conn, response, err := g.dial(session)
	if err != nil {
		g.t.Fatalf("dial: %v (%+v)", err, response)
	}
	c := &client[In, Out]{t: g.t, conn: conn, events: make(chan Out, 10_000)}
	pong := conn.PingHandler()
	conn.SetPingHandler(func(data string) error {
		if c.mute.Load() {
			return nil
		}
		return pong(data)
	})
	go func() {
		defer close(c.events)
		for {
			_, message, err := conn.ReadMessage()
			if err != nil {
				c.end = err
				return
			}
			agree[Out](g.t, message)
			var event Out
			if err := json.Unmarshal(message, &event); err != nil {
				g.t.Error(err)
			}
			c.events <- event
		}
	}()
	g.t.Cleanup(func() { _ = conn.Close() })
	return c
}

// agree holds an event against the contract, whose schemas are called like the types.
func agree[Event any](t *testing.T, message []byte) {
	t.Helper()
	if err := contracttest.Event(reflect.TypeFor[Event]().Name(), message); err != nil {
		t.Error(err)
	}
}

func (c *client[In, Out]) send(events ...In) {
	c.t.Helper()
	for _, event := range events {
		message, err := json.Marshal(event)
		if err != nil {
			c.t.Fatal(err)
		}
		agree[In](c.t, message)
		c.sendRaw(string(message))
	}
}

func (c *client[In, Out]) sendRaw(message string) {
	c.t.Helper()
	if err := c.conn.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
		c.t.Fatalf("send %.100s: %v", message, err)
	}
}

// next returns the next event that the client gets.
func (c *client[In, Out]) next() Out {
	c.t.Helper()
	select {
	case event, open := <-c.events:
		if !open {
			c.t.Fatalf("the session is over: %v", c.end)
		}
		return event
	case <-time.After(10 * time.Minute):
		c.t.Fatal("no event came")
		panic("unreachable")
	}
}

// ended expects that the session is over and that nothing but events came before.
func (c *client[In, Out]) ended(code int, reason string) {
	c.t.Helper()
	for {
		select {
		case event, open := <-c.events:
			if open {
				c.t.Fatalf("unexpected event %+v", event)
			}
			var closed *websocket.CloseError
			if !errors.As(c.end, &closed) || closed.Code != code || closed.Text != reason {
				c.t.Fatalf("the session ended with %v, want %d %q", c.end, code, reason)
			}
			return
		case <-time.After(10 * time.Minute):
			c.t.Fatal("the session goes on")
		}
	}
}

// stage is the provider's side of a session, which the test plays.
type stage[In, Out any] struct {
	t      *testing.T
	id     func(*Out) *string
	events chan Out

	mu       sync.Mutex
	said     int
	received []In
	sessions int
	absent   error          // what connect fails with
	respond  func(In) error // what Send does
	defect   any            // what Events panics with
	ctx      context.Context
	config   any
}

func newStage[In, Out any](t *testing.T, id func(*Out) *string) *stage[In, Out] {
	return &stage[In, Out]{t: t, id: id, events: make(chan Out, 10_000)}
}

func (s *stage[In, Out]) open(ctx context.Context, cfg any) (conversation[In, Out], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx, s.config = ctx, cfg
	if s.absent != nil {
		return nil, s.absent
	}
	s.sessions++
	return s, nil
}

func (s *stage[In, Out]) Send(event In) error {
	message, err := json.Marshal(event)
	if err != nil {
		return err
	}
	agree[In](s.t, message)
	s.mu.Lock()
	s.received = append(s.received, event)
	respond, ctx := s.respond, s.ctx
	s.mu.Unlock()
	if ctx.Err() != nil || respond == nil {
		return ctx.Err()
	}
	return respond(event)
}

func (s *stage[In, Out]) Events() <-chan Out {
	if s.defect != nil {
		panic(s.defect)
	}
	return s.events
}

func (s *stage[In, Out]) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions--
	return nil
}

// say sends events, which it numbers as every adapter does.
func (s *stage[In, Out]) say(events ...Out) {
	for _, event := range events {
		s.mu.Lock()
		s.said++
		*s.id(&event) = fmt.Sprintf("evt_%06d", s.said)
		s.mu.Unlock()
		s.events <- event
	}
}

func (s *stage[In, Out]) got() []In {
	synctest.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.received)
}

// oneNano is the price of every token and of every second of audio.
type oneNano struct{ unknown bool }

func (p oneNano) Estimate(request pricing.EstimateRequest) pricing.EstimateResult {
	if p.unknown {
		return pricing.EstimateResult{Source: pricing.SourceMissing}
	}
	tokens := request.InputTokens + request.OutputTokens + request.InputAudioTokens + request.OutputAudioTokens
	nanos := int64(tokens)
	if strings.HasPrefix(request.Model, "bytedance/") {
		nanos = int64(request.AudioSeconds)
	}
	return pricing.EstimateResult{TotalNanos: nanos, Source: pricing.SourceTable}
}

func (oneNano) Lookup(string) (pricing.Entry, bool) { return pricing.Entry{}, true }

// fakeSessions are the durable records of sessions.
type fakeSessions struct {
	mu                        sync.Mutex
	issued                    []durablesession.Claims
	states                    map[string]string // by JTI
	issueErr, claimErr, close error
}

func (s *fakeSessions) Issue(_ context.Context, claims durablesession.Claims) (durablesession.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.issueErr == nil {
		s.issued = append(s.issued, claims)
		s.states[claims.JTI] = "issued"
	}
	return durablesession.Record{}, s.issueErr
}

func (s *fakeSessions) Claim(_ context.Context, claims durablesession.Claims) (durablesession.Claim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claimErr != nil {
		return durablesession.Claim{}, s.claimErr
	}
	if !slices.ContainsFunc(s.issued, func(issued durablesession.Claims) bool { return reflect.DeepEqual(issued, claims) }) {
		return durablesession.Claim{}, durablesession.ErrNotFound
	}
	if s.states[claims.JTI] != "issued" {
		return durablesession.Claim{}, durablesession.ErrAlreadyClaimed
	}
	s.states[claims.JTI] = "active"
	return durablesession.Claim{JTI: claims.JTI, ProjectID: claims.ProjectID, FencingToken: "token"}, nil
}

func (s *fakeSessions) end(ctx context.Context, claim durablesession.Claim, state string) (durablesession.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() == nil && s.states[claim.JTI] == "active" && claim.FencingToken == "token" {
		s.states[claim.JTI] = state
	}
	return durablesession.Record{}, s.close
}

func (s *fakeSessions) FailPreConnect(ctx context.Context, claim durablesession.Claim) (durablesession.Record, error) {
	return s.end(ctx, claim, "released")
}

func (s *fakeSessions) FailAfterConnect(ctx context.Context, claim durablesession.Claim, nanos int64) (durablesession.Record, error) {
	return s.end(ctx, claim, fmt.Sprintf("failed, %d", nanos))
}

func (s *fakeSessions) Complete(ctx context.Context, claim durablesession.Claim, nanos int64) (durablesession.Record, error) {
	return s.end(ctx, claim, fmt.Sprintf("completed, %d", nanos))
}

// state returns the state of the latest session.
func (s *fakeSessions) state() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.issued) == 0 {
		return "none"
	}
	return s.states[s.issued[len(s.issued)-1].JTI]
}

// fakeBudget is the hard budget of the project.
type fakeBudget struct {
	delay              time.Duration // of a charge
	mu                 sync.Mutex
	limit              int64
	held               []int64
	charged            []int64
	booked             map[string]int64 // the charges by their IDs
	silent             bool             // the answers to charges are lost
	dispatched         int
	reserveErr         error
	dispatchErr, broke error
	released           int
}

func (b *fakeBudget) HasActivePolicy(context.Context, string, string) (bool, error) { return true, nil }

func (b *fakeBudget) Reserve(_ context.Context, command durablebudget.ReserveCommand) (durablebudget.Reservation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reserveErr != nil {
		return durablebudget.Reservation{}, b.reserveErr
	}
	b.held = append(b.held, command.AmountNanos)
	return durablebudget.Reservation{ID: command.ID, RequestedNanos: command.AmountNanos}, nil
}

func (b *fakeBudget) MarkDispatched(context.Context, string, string) (durablebudget.Reservation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dispatchErr == nil {
		b.dispatched++
	}
	return durablebudget.Reservation{}, b.dispatchErr
}

func (b *fakeBudget) Settle(context.Context, string, string, int64) (durablebudget.Reservation, error) {
	panic("the durable session settles the reservation")
}

func (b *fakeBudget) Release(context.Context, string, string) (durablebudget.Reservation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.released++
	return durablebudget.Reservation{}, nil
}

func (b *fakeBudget) Charge(ctx context.Context, id, organizationID, projectID string, nanos int64) error {
	time.Sleep(b.delay)
	b.mu.Lock()
	defer b.mu.Unlock()
	if ctx.Err() != nil || organizationID != "organization" || projectID != "project" {
		return errors.New("bad charge")
	}
	if b.broke != nil {
		return b.broke
	}
	if booked, repeated := b.booked[id]; repeated {
		if booked != nanos {
			return durablebudget.ErrConflict
		}
		return nil
	}
	if nanos > b.limit {
		return durablebudget.ErrBudgetExceeded
	}
	b.limit -= nanos
	b.charged = append(b.charged, nanos)
	if b.booked == nil {
		b.booked = map[string]int64{}
	}
	b.booked[id] = nanos
	if b.silent {
		return errors.New("connection reset")
	}
	return nil
}

func (b *fakeBudget) charges() []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.charged)
}

// network connects clients to a server without the operating system.
type network struct {
	connections chan net.Conn
	closed      chan struct{}
	close       func()
}

func newNetwork() *network {
	closed := make(chan struct{})
	return &network{connections: make(chan net.Conn), closed: closed, close: sync.OnceFunc(func() { close(closed) })}
}

func (n *network) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	near, far := net.Pipe()
	select {
	case n.connections <- far:
		return near, nil
	case <-n.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (n *network) Accept() (net.Conn, error) {
	select {
	case conn := <-n.connections:
		return conn, nil
	case <-n.closed:
		return nil, net.ErrClosed
	}
}

func (n *network) Close() error {
	n.close()
	return nil
}

func (n *network) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 80} }
