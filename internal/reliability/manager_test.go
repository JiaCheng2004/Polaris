package reliability

import (
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// journal records what the manager reports to the metrics.
type journal struct {
	mu      sync.Mutex
	entries []string
}

func (j *journal) add(parts ...string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.entries = append(j.entries, strings.Join(parts, " "))
}

func (j *journal) IncBreakerTransition(provider, model, from, to string) {
	j.add("circuit", provider, model, from, to)
}
func (j *journal) IncShed(provider, reason string)         { j.add("shed", provider, reason) }
func (j *journal) IncRetryBudgetExhausted(provider string) { j.add("retries", provider) }

func newTestManager(cfg Config) (*Manager, *clock, *journal) {
	log := &journal{}
	m := NewManager(cfg, log)
	at := &clock{now: time.Unix(10_000, 0)}
	m.now = at.read
	return m, at, log
}

var (
	ok          = execution.Outcome{Status: 200, Latency: time.Second}
	overload    = execution.Outcome{Status: 503, Latency: time.Millisecond}
	badRequest  = execution.Outcome{Status: 400, Latency: time.Millisecond}
	unreachable = execution.Outcome{Err: errors.New("connection refused"), Unreachable: true}
	abandoned   = execution.Outcome{Err: errors.New("canceled"), Local: true}
)

func admit(t *testing.T, m *Manager, provider, model string) execution.Admission {
	t.Helper()
	admitted, err := m.Admit(provider, model)
	if err != nil {
		t.Fatalf("Admit(%s, %s) = %v", provider, model, err)
	}
	return admitted
}

func send(t *testing.T, m *Manager, provider, model string, times int, outcome execution.Outcome) {
	t.Helper()
	for range times {
		admit(t, m, provider, model).Finish(outcome)
	}
}

func wantRefusal(t *testing.T, m *Manager, provider, model, reason string) {
	t.Helper()
	if _, err := m.Admit(provider, model); err == nil || !strings.HasSuffix(err.Error(), reason) {
		t.Fatalf("Admit(%s, %s) = %v, want %s", provider, model, err, reason)
	}
}

// breaker opens after two failures of three requests and closes after two probes.
var breaker = Config{Breaker: BreakerConfig{ErrorRate: 0.5, MinSamples: 3, OpenFor: 10 * time.Second, HalfOpenProbes: 2}}

func TestVerdicts(t *testing.T) {
	upstream := func(status int) error {
		return apierror.ProviderAPIError("Acme", status, apierror.ProviderErrorDetails{})
	}
	for name, test := range map[string]struct {
		outcome           execution.Outcome
		connection, model verdict
	}{
		"success":               {ok, succeeded, succeeded},
		"overload":              {overload, succeeded, failed},
		"rate limit":            {execution.Outcome{Status: 429}, succeeded, failed},
		"refused credentials":   {execution.Outcome{Status: 401}, succeeded, failed},
		"unknown model":         {execution.Outcome{Status: 404}, succeeded, failed},
		"invalid request":       {badRequest, succeeded, answered},
		"too large":             {execution.Outcome{Status: 413}, succeeded, answered},
		"translated overload":   {execution.Outcome{Status: 200, Err: upstream(500)}, succeeded, failed},
		"translated quota":      {execution.Outcome{Status: 402, Err: upstream(402)}, succeeded, failed},
		"translated refusal":    {execution.Outcome{Status: 400, Err: upstream(400)}, succeeded, answered},
		"invalid response":      {execution.Outcome{Status: 200, Err: apierror.InvalidResponse("no choices")}, succeeded, failed},
		"response cut off":      {execution.Outcome{Status: 200, Err: io.ErrUnexpectedEOF}, succeeded, failed},
		"no response":           {execution.Outcome{Err: errors.New("timeout")}, succeeded, failed},
		"refused by a limit":    {execution.Outcome{Status: 200, Err: apierror.ProviderTransportError(execution.ErrProviderAdmissionRejected, "Acme")}, succeeded, unknown},
		"unreachable":           {unreachable, failed, unknown},
		"caller left":           {abandoned, unknown, unknown},
		"caller left in answer": {execution.Outcome{Status: 200, Local: true}, succeeded, unknown},
	} {
		if connection, model := judgeConnection(test.outcome), judgeModel(test.outcome); connection != test.connection || model != test.model {
			t.Errorf("%s: connection %d, model %d, want %d and %d", name, connection, model, test.connection, test.model)
		}
	}
}

func TestFailuresStopOnlyTheirModel(t *testing.T) {
	m, _, log := newTestManager(breaker)
	send(t, m, "acme", "large", 1, ok)
	send(t, m, "acme", "large", 2, overload)
	wantRefusal(t, m, "acme", "large", "large: breaker_open")
	send(t, m, "acme", "small", 1, ok)
	send(t, m, "acme", "", 1, ok) // an upload, for example
	if want := []string{"circuit acme large closed open", "shed acme breaker_open"}; !slices.Equal(log.entries, want) {
		t.Fatalf("metrics = %q, want %q", log.entries, want)
	}
}

func TestUnreachableProviderStopsAllItsModels(t *testing.T) {
	m, _, log := newTestManager(breaker)
	send(t, m, "acme", "large", 2, unreachable)
	send(t, m, "acme", "", 1, unreachable)
	wantRefusal(t, m, "acme", "large", "acme: breaker_open")
	wantRefusal(t, m, "acme", "small", "acme: breaker_open")
	wantRefusal(t, m, "acme", "", "acme: breaker_open")
	send(t, m, "other", "large", 1, ok)
	if log.entries[0] != "circuit acme  closed open" {
		t.Fatalf("metrics = %q", log.entries)
	}
}

// Otherwise a single caller could stop a model for all others.
func TestCallersCannotOpenACircuit(t *testing.T) {
	m, _, _ := newTestManager(breaker)
	send(t, m, "acme", "large", 50, badRequest)
	send(t, m, "acme", "large", 50, abandoned)
	send(t, m, "acme", "", 50, overload) // nobody can tell which model is meant
	send(t, m, "acme", "large", 1, ok)
	if health := m.Health("acme", "large"); health.Refused || health.ErrorRate != 0 {
		t.Fatalf("health = %+v", health)
	}
}

func TestCircuitNeedsEnoughFailures(t *testing.T) {
	m, at, _ := newTestManager(breaker)
	send(t, m, "acme", "large", 2, overload) // too few requests
	at.advance(30 * time.Second)
	send(t, m, "acme", "large", 2, overload) // the first ones are forgotten
	send(t, m, "acme", "large", 3, ok)
	send(t, m, "acme", "large", 1, overload) // 3 of 6
	wantRefusal(t, m, "acme", "large", "breaker_open")
}

func TestCircuitClosesAfterEnoughProbes(t *testing.T) {
	m, at, log := newTestManager(breaker)
	send(t, m, "acme", "large", 3, overload)
	at.advance(9 * time.Second)
	wantRefusal(t, m, "acme", "large", "breaker_open")
	at.advance(time.Second)

	first, second := admit(t, m, "acme", "large"), admit(t, m, "acme", "large")
	wantRefusal(t, m, "acme", "large", "breaker_open")
	first.Finish(abandoned) // says nothing, so another probe may pass
	third := admit(t, m, "acme", "large")
	third.Finish(badRequest) // the model answers again
	wantRefusal(t, m, "acme", "large", "breaker_open")
	second.Finish(ok)
	send(t, m, "acme", "large", 2, overload) // begins from zero
	send(t, m, "acme", "large", 1, ok)
	var circuits []string
	for _, entry := range log.entries {
		if strings.HasPrefix(entry, "circuit") {
			circuits = append(circuits, entry)
		}
	}
	want := []string{"circuit acme large closed open", "circuit acme large open half_open", "circuit acme large half_open closed"}
	if !slices.Equal(circuits, want) {
		t.Fatalf("transitions = %q, want %q", circuits, want)
	}
}

func TestFailedProbeOpensTheCircuitAgain(t *testing.T) {
	m, at, _ := newTestManager(breaker)
	send(t, m, "acme", "large", 3, overload)
	at.advance(10 * time.Second)
	passing, failing := admit(t, m, "acme", "large"), admit(t, m, "acme", "large")
	passing.Finish(ok)
	failing.Finish(overload)
	at.advance(9 * time.Second)
	wantRefusal(t, m, "acme", "large", "breaker_open")
	at.advance(time.Second)
	send(t, m, "acme", "large", 2, ok)
	if m.Health("acme", "large").Refused {
		t.Fatal("the circuit is not closed")
	}
}

// A stream can last for minutes. It proves that the model works long before.
func TestStreamPassesAsProbeOnceItBegins(t *testing.T) {
	m, at, _ := newTestManager(breaker)
	send(t, m, "acme", "large", 3, overload)
	at.advance(10 * time.Second)
	first := admit(t, m, "acme", "large")
	first.Streaming()
	first.Streaming()
	second := admit(t, m, "acme", "large")
	wantRefusal(t, m, "acme", "large", "breaker_open")
	second.Streaming()
	send(t, m, "acme", "large", 5, ok) // closed
	first.Finish(overload)             // belongs to the past
	if health := m.Health("acme", "large"); health.Refused || health.ErrorRate != 0 {
		t.Fatalf("health = %+v", health)
	}

	send(t, m, "acme", "large", 5, overload)
	at.advance(10 * time.Second)
	broken := admit(t, m, "acme", "large")
	broken.Streaming()
	broken.Finish(execution.Outcome{Status: 200, Err: io.ErrUnexpectedEOF})
	wantRefusal(t, m, "acme", "large", "breaker_open")
	at.advance(10 * time.Second)
	left := admit(t, m, "acme", "large")
	left.Streaming()
	left.Finish(execution.Outcome{Status: 200, Local: true}) // has passed all the same
	last := admit(t, m, "acme", "large")
	wantRefusal(t, m, "acme", "large", "breaker_open")
	last.Finish(ok)
	send(t, m, "acme", "large", 5, ok)
}

// While a circuit is closed, it only counts how a stream ends, not that it has begun.
func TestBrokenStreamsOpenTheCircuit(t *testing.T) {
	m, _, _ := newTestManager(breaker)
	for range 3 {
		stream := admit(t, m, "acme", "large")
		stream.Streaming()
		stream.Finish(execution.Outcome{Status: 200, Err: io.ErrUnexpectedEOF})
	}
	wantRefusal(t, m, "acme", "large", "breaker_open")
}

func TestStreamsProveTheConnection(t *testing.T) {
	m, at, _ := newTestManager(breaker)
	send(t, m, "acme", "large", 3, unreachable)
	wantRefusal(t, m, "acme", "small", "breaker_open")
	at.advance(10 * time.Second)
	for range 2 {
		admit(t, m, "acme", "large").Streaming() // and goes on
	}
	send(t, m, "acme", "small", 5, ok)
}

func TestDefaults(t *testing.T) {
	m, at, _ := newTestManager(Config{})
	send(t, m, "acme", "large", 19, overload)
	send(t, m, "acme", "large", 1, overload)
	at.advance(30*time.Second - 1)
	wantRefusal(t, m, "acme", "large", "breaker_open")
	at.advance(1)
	for range 3 {
		defer admit(t, m, "acme", "large").Finish(ok)
	}
	wantRefusal(t, m, "acme", "large", "breaker_open")

	send(t, m, "acme", "small", 100, ok)
	retries := 0
	for m.AllowRetry("acme") {
		retries++
	}
	if want := minRetries + 20; retries != want {
		t.Errorf("%d retries after 100 successes, want %d", retries, want)
	}
}

// A request that was sent during an outage can fail long after it.
func TestLateResultsDoNotCount(t *testing.T) {
	m, at, _ := newTestManager(breaker)
	var late []execution.Admission
	for range 4 {
		late = append(late, admit(t, m, "acme", "large"))
	}
	send(t, m, "acme", "large", 4, overload) // as many as may still succeed
	send(t, m, "acme", "small", 1, ok)
	wantHalfOpen := func() {
		t.Helper()
		views := m.Snapshot()
		if !slices.ContainsFunc(views, func(view View) bool { return view.Model == "large" && view.Breaker == HalfOpen }) {
			t.Fatalf("views = %+v, want a half-open circuit", views)
		}
	}
	at.advance(10 * time.Second)
	wantHalfOpen()
	late[0].Finish(overload)
	late[1].Finish(ok)
	late[1].Finish(ok)
	wantHalfOpen()
	probe := admit(t, m, "acme", "large")
	late[2].Finish(overload)
	late[3].Streaming()
	late[3].Finish(ok)
	wantHalfOpen()
	probe.Finish(ok)
	wantHalfOpen()
	send(t, m, "acme", "large", 1, ok)
	if views := m.Snapshot(); views[1].Breaker != Closed || views[1].Inflight != 0 {
		t.Fatalf("views = %+v", views)
	}
}

func TestReloadAppliesToOpenCircuits(t *testing.T) {
	cfg := breaker
	cfg.Breaker.HalfOpenProbes = 5
	m, at, _ := newTestManager(cfg)
	send(t, m, "acme", "large", 3, overload)
	cfg.Breaker.OpenFor = time.Second
	m.Reconfigure(cfg)
	at.advance(time.Second)
	send(t, m, "acme", "large", 3, ok)
	cfg.Breaker.HalfOpenProbes = 1 // fewer than have passed already
	m.Reconfigure(cfg)
	send(t, m, "acme", "large", 10, ok)
	m.Reconfigure(Config{})
	at.advance(30 * time.Second)
	send(t, m, "acme", "large", 19, overload)
	if m.Health("acme", "large").Refused {
		t.Fatal("the circuit opened before the default of 20 samples")
	}
	send(t, m, "acme", "large", 1, overload)
	wantRefusal(t, m, "acme", "large", "breaker_open")
}

// simulate sends a request every 100 ms, of which model decides how long it
// takes and how it ends. It returns how many were refused.
func simulate(m *Manager, at *clock, duration time.Duration, model func(request int) (time.Duration, execution.Outcome)) (refused int) {
	const step = 100 * time.Millisecond
	type running struct {
		admission execution.Admission
		outcome   execution.Outcome
	}
	ending := map[int][]running{}
	for tick := range int(duration / step) {
		for _, request := range ending[tick] {
			request.admission.Finish(request.outcome)
		}
		if admitted, err := m.Admit("acme", "large"); err != nil {
			refused++
		} else {
			latency, outcome := model(tick)
			end := tick + max(1, int(latency/step))
			ending[end] = append(ending[end], running{admitted, outcome})
		}
		at.advance(step)
	}
	return refused
}

func TestCircuitUnderTraffic(t *testing.T) {
	slow := execution.Outcome{Status: 200, Latency: time.Minute}
	for name, test := range map[string]struct {
		model      func(int) (time.Duration, execution.Outcome)
		wantCalm   bool
		maxRefused int
	}{
		// Refusals arrive at once and answers after a minute, so nothing but
		// failures is known at first.
		"a third is rate limited": {model: func(request int) (time.Duration, execution.Outcome) {
			if request%3 == 0 {
				return 0, execution.Outcome{Status: 429}
			}
			return time.Minute, slow
		}, wantCalm: true},
		"healthy": {model: func(int) (time.Duration, execution.Outcome) { return time.Minute, slow }, wantCalm: true},
		"outage":  {model: func(int) (time.Duration, execution.Outcome) { return 0, overload }},
		"requests hang": {model: func(int) (time.Duration, execution.Outcome) {
			return time.Minute, execution.Outcome{Err: errors.New("timeout")}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			m, at, _ := newTestManager(Config{})
			refused := simulate(m, at, 3*time.Minute, test.model)
			if calm := refused == 0; calm != test.wantCalm {
				t.Fatalf("%d of 1800 requests were refused", refused)
			}
		})
	}
}

func TestProviderLimit(t *testing.T) {
	cfg := breaker
	cfg.Shed = ShedConfig{Enabled: true, PerProviderMaxInflight: 2}
	m, at, log := newTestManager(cfg)
	first, second := admit(t, m, "acme", "large"), admit(t, m, "acme", "small")
	wantRefusal(t, m, "acme", "tiny", "acme: provider_full")
	if !m.Health("acme", "tiny").Refused || m.Health("other", "tiny").Refused {
		t.Fatal("the router does not learn which provider is full")
	}
	first.Finish(ok)
	first.Finish(ok)
	third := admit(t, m, "acme", "tiny")
	wantRefusal(t, m, "acme", "", "acme: provider_full")
	second.Finish(ok)
	third.Finish(ok)
	if want := []string{"shed acme provider_full", "shed acme provider_full"}; !slices.Equal(log.entries, want) {
		t.Fatalf("metrics = %q, want %q", log.entries, want)
	}

	// Whoever is refused by one of the two gives the permission of the other back.
	send(t, m, "acme", "large", 2, overload)
	for range 5 {
		wantRefusal(t, m, "acme", "large", "large: breaker_open")
	}
	at.advance(10 * time.Second)
	first, second = admit(t, m, "acme", "tiny"), admit(t, m, "acme", "tiny")
	for range 5 {
		wantRefusal(t, m, "acme", "large", "acme: provider_full")
	}
	first.Finish(ok)
	second.Finish(ok)
	send(t, m, "acme", "large", 2, ok)
	if m.Health("acme", "large").Refused {
		t.Fatal("the circuit is not closed")
	}

	cfg.Shed.Enabled = false
	m.Reconfigure(cfg)
	for range 5 {
		admit(t, m, "acme", "tiny")
	}
}

func TestHealth(t *testing.T) {
	m, at, _ := newTestManager(Config{})
	if health := m.Health("acme", "large"); health != (Health{}) || len(m.Snapshot()) != 0 {
		t.Fatalf("health of a model without requests = %+v, circuits = %+v", health, m.Snapshot())
	}
	send(t, m, "acme", "large", 1, execution.Outcome{Status: 200, Latency: 1000 * time.Millisecond})
	send(t, m, "acme", "large", 1, execution.Outcome{Status: 200, Latency: 2000 * time.Millisecond})
	send(t, m, "acme", "large", 2, overload) // its latency says nothing
	if health := m.Health("acme", "large"); health.Latency != 1200*time.Millisecond || health.ErrorRate != 0.5 {
		t.Fatalf("health = %+v", health)
	}
	if views := m.Snapshot(); views[1].Model != "large" || views[1].Score != 0.5 {
		t.Fatalf("views = %+v, want a score of a half", views)
	}
	send(t, m, "acme", "small", 4, unreachable) // 4 of 8 requests to the provider
	if health := m.Health("acme", "large"); health.ErrorRate != 0.75 {
		t.Fatalf("health = %+v, want both error rates combined", health)
	}
	at.advance(30 * time.Second)
	if health := m.Health("acme", "large"); health != (Health{}) {
		t.Fatalf("health = %+v long after the last request", health)
	}
	send(t, m, "acme", "large", 1, execution.Outcome{Status: 200, Latency: 9 * time.Second})
	admit(t, m, "acme", "large")
	admit(t, m, "acme", "small")
	if health := m.Health("acme", "large"); health != (Health{Latency: 9 * time.Second, Inflight: 1}) {
		t.Fatalf("health = %+v, want one running request and no trace of the old latency", health)
	}
	send(t, m, "acme", "large", 1, execution.Outcome{Status: 200, Latency: 4 * time.Second})
	if health := m.Health("acme", "large"); health.Latency != 8*time.Second {
		t.Fatalf("latency = %s, want one between the last two", health.Latency)
	}
}

func TestSnapshot(t *testing.T) {
	m, at, _ := newTestManager(breaker)
	send(t, m, "zeta", "z", 1, ok)
	send(t, m, "acme", "large", 1, ok)
	send(t, m, "acme", "large", 2, overload)
	at.advance(time.Second)
	defer admit(t, m, "acme", "small").Finish(ok)
	encoded, err := json.Marshal(m.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	want := `[` +
		`{"provider":"acme","samples":3,"error_rate":0,"ewma_latency_ms":1000,"health_score":1,"breaker":"closed","inflight":1},` +
		`{"provider":"acme","model":"large","samples":3,"error_rate":0.6666666666666666,"ewma_latency_ms":1000,"health_score":0,"breaker":"open","inflight":0},` +
		`{"provider":"acme","model":"small","samples":0,"error_rate":0,"ewma_latency_ms":0,"health_score":1,"breaker":"closed","inflight":1},` +
		`{"provider":"zeta","samples":1,"error_rate":0,"ewma_latency_ms":1000,"health_score":1,"breaker":"closed","inflight":0},` +
		`{"provider":"zeta","model":"z","samples":1,"error_rate":0,"ewma_latency_ms":1000,"health_score":1,"breaker":"closed","inflight":0}]`
	if string(encoded) != want {
		t.Fatalf("snapshot = %s\nwant       %s", encoded, want)
	}
	at.advance(30 * time.Second)
	if views := m.Snapshot(); len(views) != 3 || views[1].Breaker != HalfOpen {
		t.Fatalf("views = %+v, want the provider and model in use, and the circuit that waits for probes", views)
	}
}

func TestGlobalLimit(t *testing.T) {
	m, _, log := newTestManager(Config{})
	first, _ := m.AdmitGlobal()
	second, _ := m.AdmitGlobal()
	m.Reconfigure(Config{Shed: ShedConfig{Enabled: true, GlobalMaxInflight: 2}}) // counts them, too
	if _, admitted := m.AdmitGlobal(); admitted {
		t.Fatal("a third request was admitted")
	}
	first()
	third, admitted := m.AdmitGlobal()
	if !admitted {
		t.Fatal("no request was admitted after one had ended")
	}
	second()
	third()
	if left := m.requests.Load(); left != 0 || !slices.Equal(log.entries, []string{"shed global global_full"}) {
		t.Fatalf("%d requests left, metrics = %q", left, log.entries)
	}
}

func TestRetriesAreLimited(t *testing.T) {
	allowed := func(m *Manager) (count int) {
		for m.AllowRetry("acme") {
			count++
		}
		return count
	}
	m, at, log := newTestManager(Config{RetryBudgetRatio: 0.5})
	if got := allowed(m); got != minRetries {
		t.Fatalf("%d retries without any success, want %d", got, minRetries)
	}
	if !slices.Equal(log.entries, []string{"retries acme"}) {
		t.Fatalf("metrics = %q", log.entries)
	}
	send(t, m, "acme", "large", 100, ok)
	send(t, m, "acme", "large", 100, badRequest)
	if got := allowed(m); got != 50 {
		t.Fatalf("%d retries after 100 successes, want 50", got)
	}
	at.advance(retryHalfLife) // 60 retries and 100 successes count half
	if got := allowed(m); got != 5 {
		t.Fatalf("%d retries after the half-life, want 5", got)
	}
	at.advance(time.Hour)
	if got := allowed(m); got != minRetries {
		t.Fatalf("%d retries after a long pause, want %d", got, minRetries)
	}
	at.advance(time.Hour)
	send(t, m, "acme", "large", 100, ok)
	if got := allowed(m); got != minRetries+50 {
		t.Fatalf("%d retries after a pause and 100 successes, want %d", got, minRetries+50)
	}
}

func TestConcurrentRequests(t *testing.T) {
	cfg := breaker
	cfg.Shed = ShedConfig{Enabled: true, PerProviderMaxInflight: 8, GlobalMaxInflight: 8}
	m := NewManager(cfg, nil)
	var group sync.WaitGroup
	for worker := range 16 {
		group.Go(func() {
			for request := range 200 {
				release, admitted := m.AdmitGlobal()
				if !admitted {
					continue
				}
				if admission, err := m.Admit("acme", []string{"large", "small"}[worker%2]); err == nil {
					go admission.Streaming()
					admission.Finish([]execution.Outcome{ok, overload, badRequest, unreachable, abandoned}[request%5])
				}
				m.AllowRetry("acme")
				m.Health("acme", "large")
				m.Snapshot()
				release()
			}
		})
	}
	group.Wait()
	for _, view := range m.Snapshot() {
		if view.Inflight != 0 {
			t.Errorf("%+v is still in flight", view)
		}
	}
	if left := m.requests.Load(); left != 0 {
		t.Errorf("%d gateway requests left", left)
	}
}
