package semcache

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
)

var (
	scope    = Scope{Project: "p1", Policy: "policy", Provider: "openai", Model: "openai/gpt-6.2-sol"}
	settings = Settings{EmbeddingModel: "openai/embed", Threshold: 0.9, TTL: time.Hour, MaxEntries: 100, MaxTurns: 4, MaxTemperature: 0.3}
)

// wordEmbedder makes texts with the same words similar.
type wordEmbedder struct {
	mu    sync.Mutex
	calls int
	err   error
	embed func(ctx context.Context, text string) ([]float32, error)
}

func (e *wordEmbedder) Embed(ctx context.Context, model, text string) ([]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if model != settings.EmbeddingModel {
		return nil, fmt.Errorf("unexpected model %q", model)
	}
	if e.err != nil {
		return nil, e.err
	}
	if e.embed != nil {
		return e.embed(ctx, text)
	}
	vector := make([]float32, 256)
	for word := range strings.FieldsSeq(strings.ToLower(text)) {
		h := fnv.New32a()
		_, _ = h.Write([]byte(word))
		vector[h.Sum32()%256]++
	}
	return vector, nil
}

func (e *wordEmbedder) fail(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.err = err
}

type gauges struct {
	mu       sync.Mutex
	events   []string
	scores   []float64
	degraded bool
}

func (g *gauges) IncCacheEvent(status, provider string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.events = append(g.events, status+" "+provider)
}

func (g *gauges) ObserveSemanticSimilarity(score float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.scores = append(g.scores, score)
}

func (g *gauges) SetSemcacheDegraded(degraded bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.degraded = degraded
}

// failingStore fails while err is set.
type failingStore struct {
	AnswerStore
	err error
}

func (s *failingStore) Get(ctx context.Context, key string) (string, bool, error) {
	if s.err != nil {
		return "", false, s.err
	}
	return s.AnswerStore.Get(ctx, key)
}

func (s *failingStore) SetBounded(ctx context.Context, namespace, key, value string, ttl time.Duration, limit int) error {
	if s.err != nil {
		return s.err
	}
	return s.AnswerStore.SetBounded(ctx, namespace, key, value, ttl, limit)
}

func newStore(t testing.TB) *cache.Memory {
	store := cache.NewMemory()
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// chat builds a request with temperature 0 from messages such as "user: hello".
func chat(messages ...string) *modality.ChatRequest {
	temperature := 0.0
	req := &modality.ChatRequest{Model: "openai/gpt-6.2-sol", Temperature: &temperature}
	for _, message := range messages {
		role, text, _ := strings.Cut(message, ": ")
		req.Messages = append(req.Messages, modality.ChatMessage{Role: role, Content: modality.NewTextContent(text)})
	}
	return req
}

func lookup(t testing.TB, c *Cache, scope Scope, req *modality.ChatRequest) (string, Verdict) {
	t.Helper()
	answer, verdict, err := c.Query(scope, settings, req, false).Lookup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return string(answer), verdict
}

// ask looks a request up and stores the answer if there is none.
func ask(t testing.TB, c *Cache, scope Scope, req *modality.ChatRequest, answer string) (string, Verdict) {
	t.Helper()
	query := c.Query(scope, settings, req, false)
	stored, verdict, err := query.Lookup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if verdict == VerdictHit {
		return string(stored), verdict
	}
	if err := query.Store(context.Background(), []byte(answer)); err != nil {
		t.Fatal(err)
	}
	return answer, verdict
}

func TestSimilarQuestionsShareAnAnswer(t *testing.T) {
	embedder, metrics := &wordEmbedder{}, &gauges{}
	c := New(embedder, newStore(t), metrics)
	question := chat("system: be brief", "user: what is the capital of France please")
	if _, verdict := ask(t, c, scope, question, "Paris"); verdict != VerdictMiss {
		t.Fatalf("first request: %s", verdict)
	}
	if embedder.calls != 1 {
		t.Fatalf("a miss took %d embedding calls", embedder.calls)
	}
	for text, want := range map[string]Verdict{
		"what is the capital of France please": VerdictHit,
		"what is the capital of france Please": VerdictHit,
		"tell me a joke about cats":            VerdictMiss,
	} {
		answer, verdict := lookup(t, c, scope, chat("system: be brief", "user: "+text))
		if verdict != want || (verdict == VerdictHit) != (answer == "Paris") {
			t.Errorf("%q: %q, %s", text, answer, verdict)
		}
	}
	if len(metrics.scores) != 2 || metrics.scores[0] > 1 || metrics.scores[0] < 0.999 {
		t.Errorf("scores = %v", metrics.scores)
	}
	if len(metrics.events) != 4 || metrics.events[0] != "miss openai" {
		t.Errorf("events = %v", metrics.events)
	}
}

// Everything but the recent text must be equal. Each change below would get a
// wrong answer, or one that the caller may not see.
func TestDifferentRequestsDoNotShareAnswers(t *testing.T) {
	base := func() *modality.ChatRequest {
		return chat("system: be brief", "user: I am allergic to peanuts", "assistant: noted", "user: hello", "assistant: hi", "user: may I eat this")
	}
	one, half := 1.0, 0.5
	for name, change := range map[string]func(*Scope, *modality.ChatRequest){
		"project":        func(s *Scope, _ *modality.ChatRequest) { s.Project = "p2" },
		"policy":         func(s *Scope, _ *modality.ChatRequest) { s.Policy = "other" },
		"provider":       func(s *Scope, _ *modality.ChatRequest) { s.Provider = "azure" },
		"model":          func(s *Scope, _ *modality.ChatRequest) { s.Model = "openai/gpt-6-luna" },
		"requested name": func(_ *Scope, r *modality.ChatRequest) { r.Model = "fast" },
		"system prompt":  func(_ *Scope, r *modality.ChatRequest) { r.Messages[0].Content = modality.NewTextContent("be verbose") },
		"older turn": func(_ *Scope, r *modality.ChatRequest) {
			r.Messages[1].Content = modality.NewTextContent("I have no allergies")
		},
		"name":              func(_ *Scope, r *modality.ChatRequest) { r.Messages[5].Name = "alice" },
		"name of older":     func(_ *Scope, r *modality.ChatRequest) { r.Messages[1].Name = "alice" },
		"refusal":           func(_ *Scope, r *modality.ChatRequest) { r.Messages[4].Refusal = "no" },
		"tool call":         func(_ *Scope, r *modality.ChatRequest) { r.Messages[4].ToolCalls = []modality.ToolCall{{ID: "1"}} },
		"role":              func(_ *Scope, r *modality.ChatRequest) { r.Messages[4].Role = "user" },
		"one turn fewer":    func(_ *Scope, r *modality.ChatRequest) { r.Messages = r.Messages[2:] },
		"temperature":       func(_ *Scope, r *modality.ChatRequest) { third := 0.3; r.Temperature = &third },
		"top_p":             func(_ *Scope, r *modality.ChatRequest) { r.TopP = &one },
		"other top_p":       func(_ *Scope, r *modality.ChatRequest) { r.TopP = &half },
		"max tokens":        func(_ *Scope, r *modality.ChatRequest) { r.MaxTokens = 5 },
		"reasoning":         func(_ *Scope, r *modality.ChatRequest) { r.Reasoning = &modality.ReasoningOptions{} },
		"routing":           func(_ *Scope, r *modality.ChatRequest) { r.Routing = &modality.RoutingOptions{} },
		"tool choice alone": func(_ *Scope, r *modality.ChatRequest) { r.ToolChoice = []byte(`"none"`) },
	} {
		t.Run(name, func(t *testing.T) {
			c := New(&wordEmbedder{}, newStore(t), nil)
			ask(t, c, scope, base(), "answer")
			otherScope, other := scope, base()
			change(&otherScope, other)
			if answer, verdict := lookup(t, c, otherScope, other); verdict != VerdictMiss {
				t.Fatalf("%s with the answer %q", verdict, answer)
			}
			if _, verdict := lookup(t, c, scope, base()); verdict != VerdictHit {
				t.Fatalf("the same request: %s", verdict)
			}
		})
	}

	t.Run("metadata", func(t *testing.T) {
		c := New(&wordEmbedder{}, newStore(t), nil)
		ask(t, c, scope, base(), "answer")
		other := base()
		other.Metadata = map[string]string{"request": "2"}
		if _, verdict := lookup(t, c, scope, other); verdict != VerdictHit {
			t.Fatalf("metadata has no influence on the answer: %s", verdict)
		}
	})
}

func TestEligibility(t *testing.T) {
	c := New(&wordEmbedder{}, newStore(t), nil)
	temperature := func(value float64) *float64 { return &value }
	for _, test := range []struct {
		name     string
		change   func(*Scope, *Settings, *modality.ChatRequest)
		optIn    bool
		eligible bool
	}{
		{"plain", func(*Scope, *Settings, *modality.ChatRequest) {}, false, true},
		{"stream", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Stream = true }, true, false},
		{"tools", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Tools = make([]modality.ToolDefinition, 1) }, true, false},
		{"response format", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.ResponseFormat = &modality.ResponseFormat{} }, true, false},
		{"stop", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Stop = []string{"x"} }, true, false},
		{"no messages", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Messages = nil }, true, false},
		{"only a system prompt", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Messages[0].Role = "system" }, true, false},
		{"tool result", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Messages[0].Role = "tool" }, true, false},
		{"content parts", func(_ *Scope, _ *Settings, r *modality.ChatRequest) {
			r.Messages[0].Content = modality.NewPartContent(modality.ContentPart{Type: "text", Text: "x"})
		}, true, false},
		{"no content", func(_ *Scope, _ *Settings, r *modality.ChatRequest) {
			r.Messages[0].Content = modality.MessageContent{}
		}, true, false},

		{"at the maximum temperature", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Temperature = temperature(0.3) }, false, true},
		{"too warm", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Temperature = temperature(0.31) }, false, false},
		{"too warm, opted in", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Temperature = temperature(2) }, true, true},
		{"no temperature", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Temperature = nil }, false, false},
		{"no temperature, opted in", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Temperature = nil }, true, true},
		{"impossible temperature", func(_ *Scope, _ *Settings, r *modality.ChatRequest) { r.Temperature = temperature(math.NaN()) }, true, false},
		{"maximum temperature 0", func(_ *Scope, s *Settings, r *modality.ChatRequest) {
			s.MaxTemperature, r.Temperature = 0, temperature(0.1)
		}, false, false},
		{"temperature 0 at maximum 0", func(_ *Scope, s *Settings, _ *modality.ChatRequest) { s.MaxTemperature = 0 }, false, true},

		{"no policy", func(s *Scope, _ *Settings, _ *modality.ChatRequest) { s.Policy = "" }, true, false},
		{"no model", func(s *Scope, _ *Settings, _ *modality.ChatRequest) { s.Model = "" }, true, false},
		{"no project", func(s *Scope, _ *Settings, _ *modality.ChatRequest) { s.Project = "" }, false, true},
		{"no embedding model", func(_ *Scope, s *Settings, _ *modality.ChatRequest) { s.EmbeddingModel = "" }, true, false},
		{"no lifetime", func(_ *Scope, s *Settings, _ *modality.ChatRequest) { s.TTL = 0 }, true, false},
		{"no entries", func(_ *Scope, s *Settings, _ *modality.ChatRequest) { s.MaxEntries = 0 }, true, false},
		{"no turns", func(_ *Scope, s *Settings, _ *modality.ChatRequest) { s.MaxTurns = 0 }, true, false},
	} {
		scope, settings, req := scope, settings, chat("user: hello")
		test.change(&scope, &settings, req)
		if got := c.Query(scope, settings, req, test.optIn) != nil; got != test.eligible {
			t.Errorf("%s: eligible = %v", test.name, got)
		}
	}
	if c.Query(scope, settings, nil, true) != nil {
		t.Error("no request is eligible")
	}
}

// A request without a temperature gets the default of the provider, not 0.
func TestMissingTemperatureIsNotZero(t *testing.T) {
	c := New(&wordEmbedder{}, newStore(t), nil)
	ask(t, c, scope, chat("user: hello there"), "answer at 0")
	req := chat("user: hello there")
	req.Temperature = nil
	if _, verdict, _ := c.Query(scope, settings, req, true).Lookup(t.Context()); verdict != VerdictMiss {
		t.Fatalf("a request without a temperature: %s", verdict)
	}
}

func TestQueryLeavesTheRequestAlone(t *testing.T) {
	req := chat("system: a", "user: b", "assistant: c", "user: d")
	req.Metadata = map[string]string{"k": "v"}
	if New(&wordEmbedder{}, newStore(t), nil).Query(scope, settings, req, false) == nil {
		t.Fatal("not eligible")
	}
	for i, want := range []string{"a", "b", "c", "d"} {
		if got := *req.Messages[i].Content.Text; got != want {
			t.Errorf("message %d is now %q", i, got)
		}
	}
	if req.Metadata["k"] != "v" {
		t.Error("the metadata is gone")
	}
}

func TestThreshold(t *testing.T) {
	embedder := &wordEmbedder{}
	vectors := map[string][]float32{
		"user: a": {3, 4, 0}, "user: near a": {3, 4, 1}, "user: across": {0, 0, 7}, "user: against a": {-3, -4, 0}, "user: short": {3, 4},
	}
	embedder.embed = func(_ context.Context, text string) ([]float32, error) { return vectors[text], nil }
	for _, test := range []struct {
		threshold float64
		hits      string
	}{{1, "a"}, {0.98, "a, near a"}, {0, "a, near a, across"}} {
		c := New(embedder, newStore(t), nil)
		settings := settings
		settings.Threshold = test.threshold
		verdictOf := func(text string) Verdict {
			query := c.Query(scope, settings, chat("user: "+text), false)
			_, verdict, err := query.Lookup(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if text == "a" && verdict == VerdictMiss {
				if err := query.Store(t.Context(), []byte("answer")); err != nil {
					t.Fatal(err)
				}
			}
			return verdict
		}
		verdictOf("a")
		var hits []string
		for _, text := range []string{"a", "near a", "across", "against a", "short"} {
			if verdictOf(text) == VerdictHit {
				hits = append(hits, text)
			}
		}
		if got := strings.Join(hits, ", "); got != test.hits {
			t.Errorf("threshold %v: hits for %q, want %q", test.threshold, got, test.hits)
		}
	}
}

func TestTheMostSimilarQuestionWins(t *testing.T) {
	vectors := map[string][]float32{
		"user: north": {0, 1}, "user: northeast": {1, 1}, "user: east": {1, 0},
		"user: rather north": {1, 5}, "user: rather northeast": {2, 3}, "user: rather east": {5, 1},
	}
	embedder := &wordEmbedder{embed: func(_ context.Context, text string) ([]float32, error) { return vectors[text], nil }}
	c := New(embedder, newStore(t), nil)
	settings := settings
	settings.Threshold = 0.5
	for _, direction := range []string{"north", "northeast", "east"} {
		query := c.Query(scope, settings, chat("user: "+direction), false)
		if _, _, err := query.Lookup(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := query.Store(t.Context(), []byte(direction)); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"north", "northeast", "east"} {
		for _, text := range []string{want, "rather " + want} {
			answer, verdict, err := c.Query(scope, settings, chat("user: "+text), false).Lookup(t.Context())
			if string(answer) != want || verdict != VerdictHit || err != nil {
				t.Errorf("%s: %q, %s, %v", text, answer, verdict, err)
			}
		}
	}
}

func TestAnswerKeysKeepFieldsApart(t *testing.T) {
	seen := map[string]Scope{}
	for _, s := range []Scope{
		{Project: "a", Policy: "b", Provider: "c", Model: "d"},
		{Project: "a\" \"b", Provider: "c", Model: "d"},
		{Project: "a b", Provider: "c", Model: "d"},
		{Project: "a", Policy: "b c", Model: "d"},
		{Project: "a", Policy: "b", Provider: "c d"},
	} {
		key := (&Query{scope: s}).answerKey()
		if other, exists := seen[key]; exists {
			t.Errorf("%+v and %+v have the same key", s, other)
		}
		seen[key] = s
	}
}

// A caller controls the system prompt and so the number of different questions.
func TestQuestionsOfOneScopeAreBounded(t *testing.T) {
	c := New(&wordEmbedder{}, newStore(t), nil)
	for i := range 3 * settings.MaxEntries {
		ask(t, c, scope, chat(fmt.Sprintf("system: prompt %d", i), "user: hello"), "answer")
		lookup(t, c, scope, chat("system: prompt 0", "user: hello")) // keeps it in use
	}
	if got := c.index.size(); got != settings.MaxEntries {
		t.Fatalf("%d questions, want %d", got, settings.MaxEntries)
	}
	for prompt, want := range map[int]Verdict{0: VerdictHit, 1: VerdictMiss, 3*settings.MaxEntries - 1: VerdictHit} {
		if _, verdict := lookup(t, c, scope, chat(fmt.Sprintf("system: prompt %d", prompt), "user: hello")); verdict != want {
			t.Errorf("prompt %d: %s, want %s", prompt, verdict, want)
		}
	}
}

func TestQuestionsOfAllScopesAreBounded(t *testing.T) {
	const total = 20
	store := newStore(t)
	c := New(&wordEmbedder{}, store, nil)
	c.maxEntries = total
	settings := settings
	settings.MaxEntries = total / 2
	project := func(i int) Scope {
		s := scope
		s.Project = fmt.Sprint(i)
		return s
	}
	put := func(s Scope, req *modality.ChatRequest) string {
		t.Helper()
		query := c.Query(s, settings, req, false)
		if _, _, err := query.Lookup(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := query.Store(t.Context(), []byte("answer")); err != nil {
			t.Fatal(err)
		}
		return query.answerKey()
	}

	first := put(project(0), chat("user: hello"))
	for i := range total + 5 {
		put(project(i+1), chat("user: hello"))
	}
	if len(c.index.scopes) != total || c.index.size() != total {
		t.Fatalf("%d questions in %d scopes, want %d", c.index.size(), len(c.index.scopes), total)
	}
	for i, want := range map[int]Verdict{0: VerdictMiss, 5: VerdictMiss, 6: VerdictHit, total + 5: VerdictHit} {
		if _, verdict := lookup(t, c, project(i), chat("user: hello")); verdict != want {
			t.Errorf("project %d: %s, want %s", i, verdict, want)
		}
	}
	if _, found, _ := store.Get(t.Context(), first); found {
		t.Error("the answers are not bounded")
	}

	// A larger configured number is respected, and so is a smaller one afterwards.
	for _, limit := range []int{total + 5, 3} {
		settings.MaxEntries = limit
		for i := range total + 10 {
			put(scope, chat(fmt.Sprintf("system: %d", i), "user: hello"))
		}
		if got := len(c.index.scopes[scope]); got != limit || c.index.size() > max(total, limit) {
			t.Errorf("%d questions, %d in all, want %d", got, c.index.size(), limit)
		}
	}
}

func TestExpiry(t *testing.T) {
	c := New(&wordEmbedder{}, newStore(t), nil)
	now := time.Now()
	c.now = func() time.Time { return now }
	for i := range 10 {
		s := scope
		s.Policy = fmt.Sprintf("revision %d", i)
		ask(t, c, s, chat("user: hello"), "answer")
	}
	ask(t, c, scope, chat("user: hello"), "answer")
	now = now.Add(settings.TTL - time.Second)
	if _, verdict := lookup(t, c, scope, chat("user: hello")); verdict != VerdictHit {
		t.Fatalf("before the end: %s", verdict)
	}
	now = now.Add(time.Second)
	if _, verdict := lookup(t, c, scope, chat("user: hello")); verdict != VerdictMiss {
		t.Fatalf("after the end: %s", verdict)
	}
	ask(t, c, scope, chat("user: hello again"), "answer")
	if got := c.index.size(); got != 1 || len(c.index.scopes) != 1 {
		t.Fatalf("%d questions in %d scopes are left", got, len(c.index.scopes))
	}
}

func TestStoringAgainReplaces(t *testing.T) {
	c := New(&wordEmbedder{}, newStore(t), nil)
	first, second := c.Query(scope, settings, chat("user: hello"), false), c.Query(scope, settings, chat("user: hello"), false)
	for query, answer := range map[*Query]string{first: "a", second: "b"} {
		if _, verdict, _ := query.Lookup(t.Context()); verdict != VerdictMiss {
			t.Fatalf("%s: %s", answer, verdict)
		}
	}
	for _, query := range []*Query{first, second} {
		if err := query.Store(t.Context(), []byte("same time")); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.index.size(); got != 1 {
		t.Fatalf("%d questions", got)
	}
}

func TestMissingAnswerIsAMiss(t *testing.T) {
	store := &failingStore{AnswerStore: newStore(t)}
	c := New(&wordEmbedder{}, store, nil)
	ask(t, c, scope, chat("user: hello"), "answer")

	store.err = errors.New("store is down")
	query := c.Query(scope, settings, chat("user: hello"), false)
	if _, verdict, err := query.Lookup(t.Context()); verdict != VerdictMiss || !errors.Is(err, store.err) {
		t.Fatalf("store is down: %s, %v", verdict, err)
	}
	if err := query.Store(t.Context(), []byte("x")); !errors.Is(err, store.err) {
		t.Fatalf("Store() = %v", err)
	}
	store.err = nil
	if _, verdict := lookup(t, c, scope, chat("user: hello")); verdict != VerdictHit {
		t.Fatalf("store is back: %s", verdict)
	}

	store.AnswerStore = newStore(t) // lost its content
	if _, verdict := lookup(t, c, scope, chat("user: hello")); verdict != VerdictMiss {
		t.Fatalf("store is empty: %s", verdict)
	}
	if got := c.index.size(); got != 0 {
		t.Fatalf("%d questions without an answer are left", got)
	}
}

func TestStoreNeedsALookupAndAnAnswer(t *testing.T) {
	embedder := &wordEmbedder{}
	c := New(embedder, newStore(t), nil)
	query := c.Query(scope, settings, chat("user: hello"), false)
	if err := query.Store(t.Context(), []byte("answer")); err != nil || c.index.size() != 0 {
		t.Fatalf("without a lookup: %v, %d questions", err, c.index.size())
	}
	if _, _, err := query.Lookup(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, answer := range [][]byte{nil, {}, make([]byte, maxAnswerBytes+1)} {
		if err := query.Store(t.Context(), answer); err != nil || c.index.size() != 0 {
			t.Fatalf("answer of %d bytes: %v, %d questions", len(answer), err, c.index.size())
		}
	}
	if embedder.calls != 1 {
		t.Fatalf("%d embedding calls", embedder.calls)
	}
}

func TestFailingEmbeddingModelPausesLookups(t *testing.T) {
	embedder, metrics := &wordEmbedder{}, &gauges{}
	c := New(embedder, newStore(t), metrics)
	now := time.Now()
	c.now = func() time.Time { return now }
	ask(t, c, scope, chat("user: hello"), "answer")

	down := errors.New("model is down")
	embedder.fail(down)
	degraded := func() error {
		t.Helper()
		query := c.Query(scope, settings, chat("user: hello"), false)
		_, verdict, err := query.Lookup(t.Context())
		if verdict != VerdictDegraded {
			t.Fatalf("verdict = %s", verdict)
		}
		if err := query.Store(t.Context(), []byte("x")); err != nil {
			t.Fatal(err)
		}
		return err
	}
	for range maxFailures {
		if metrics.degraded {
			t.Fatal("paused too early")
		}
		if err := degraded(); !errors.Is(err, down) {
			t.Fatalf("error = %v", err)
		}
	}
	calls := embedder.calls
	if err := degraded(); err != nil || embedder.calls != calls || !metrics.degraded {
		t.Fatalf("during the pause: error %v, %d more calls, metric %v", err, embedder.calls-calls, metrics.degraded)
	}

	// One more failure after the pause is enough for the next.
	now = now.Add(pauseTime)
	if err := degraded(); !errors.Is(err, down) {
		t.Fatalf("after the pause: %v", err)
	}
	if err := degraded(); err != nil || embedder.calls != calls+1 {
		t.Fatalf("second pause: error %v, %d more calls", err, embedder.calls-calls)
	}

	now = now.Add(pauseTime)
	embedder.fail(nil)
	if _, verdict := lookup(t, c, scope, chat("user: hello")); verdict != VerdictHit || metrics.degraded {
		t.Fatalf("after the recovery: %s, metric %v", verdict, metrics.degraded)
	}
	embedder.fail(down)
	if err := degraded(); !errors.Is(err, down) || metrics.degraded {
		t.Fatalf("one failure after the recovery: %v, metric %v", err, metrics.degraded)
	}
}

func TestCancelledRequestsDoNotPauseLookups(t *testing.T) {
	embedder := &wordEmbedder{embed: func(ctx context.Context, _ string) ([]float32, error) { return []float32{1}, ctx.Err() }}
	c := New(embedder, newStore(t), nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 2 * maxFailures {
		if _, verdict, err := c.Query(scope, settings, chat("user: hello"), false).Lookup(ctx); verdict != VerdictDegraded || err == nil {
			t.Fatalf("%s, %v", verdict, err)
		}
	}
	if _, verdict := lookup(t, c, scope, chat("user: hello")); verdict != VerdictMiss {
		t.Fatalf("verdict = %s", verdict)
	}
}

func TestUselessVectorsAreFailures(t *testing.T) {
	for _, vector := range [][]float32{nil, {0, 0}, {float32(math.NaN()), 1}, {float32(math.Inf(1)), 1}} {
		c := New(&wordEmbedder{embed: func(context.Context, string) ([]float32, error) { return vector, nil }}, newStore(t), nil)
		if _, verdict, err := c.Query(scope, settings, chat("user: hello"), false).Lookup(t.Context()); verdict != VerdictDegraded || err == nil {
			t.Errorf("%v: %s, %v", vector, verdict, err)
		}
	}
}

// The embedding must neither use up the attempts that the request needs for its
// provider nor hold the request up for long.
func TestEmbeddingHasItsOwnLimits(t *testing.T) {
	var limit time.Duration
	embedder := &wordEmbedder{embed: func(ctx context.Context, _ string) ([]float32, error) {
		deadline, _ := ctx.Deadline()
		limit = time.Until(deadline)
		return []float32{1}, execution.AcquireOutboundAttempt(ctx)
	}}
	c := New(embedder, newStore(t), nil)
	ctx, cancel := execution.WithScope(t.Context(), 1, time.Minute, time.Minute)
	defer cancel()
	if err := execution.AcquireOutboundAttempt(ctx); err != nil {
		t.Fatal(err)
	}
	if _, verdict, err := c.Query(scope, settings, chat("user: hello"), false).Lookup(ctx); verdict != VerdictMiss {
		t.Fatalf("%s, %v", verdict, err)
	}
	if execution.Attempts(ctx) != 1 || limit > embedTimeout || limit < embedTimeout-time.Second {
		t.Fatalf("%d attempts of the request, time limit %s", execution.Attempts(ctx), limit)
	}
}

func TestPurge(t *testing.T) {
	fill := func() *Cache {
		c := New(&wordEmbedder{}, newStore(t), nil)
		for _, s := range []Scope{
			{Project: "p1", Policy: "x", Model: "m1"}, {Project: "p1", Policy: "x", Model: "m2"},
			{Project: "p2", Policy: "x", Model: "m1"}, {Policy: "x", Model: "m1"},
		} {
			ask(t, c, s, chat("user: hello"), "answer")
			ask(t, c, s, chat("user: something else"), "answer")
		}
		return c
	}
	for _, test := range []struct {
		project, model string
		want           int
	}{{"p1", "", 4}, {"", "m1", 6}, {"p1", "m1", 2}, {"p3", "", 0}, {"", "", 8}} {
		c := fill()
		if got := c.Purge(test.project, test.model); got != test.want || c.index.size() != 8-test.want {
			t.Errorf("Purge(%q, %q) = %d with %d left, want %d", test.project, test.model, got, c.index.size(), test.want)
		}
	}
	c := fill()
	c.Purge("p1", "")
	if _, verdict := lookup(t, c, Scope{Project: "p1", Policy: "x", Model: "m1"}, chat("user: hello")); verdict != VerdictMiss {
		t.Errorf("purged question: %s", verdict)
	}
}

func TestDisabledCache(t *testing.T) {
	for _, c := range []*Cache{nil, New(nil, newStore(t), nil), New(&wordEmbedder{}, nil, nil)} {
		query := c.Query(scope, settings, chat("user: hello"), true)
		if _, verdict, err := query.Lookup(t.Context()); verdict != VerdictBypass || err != nil {
			t.Errorf("Lookup: %s, %v", verdict, err)
		}
		if err := query.Store(t.Context(), []byte("x")); err != nil || c.Purge("", "") != 0 {
			t.Errorf("Store: %v", err)
		}
	}
}

func TestOptIn(t *testing.T) {
	for value, want := range map[string]bool{
		"semantic": true, " Semantic ": true, "no-store, semantic": true,
		"": false, "no-semantic": false, "semantically": false, "semantic=0": false, "no semantic": false,
	} {
		if got := OptIn([]string{value}); got != want {
			t.Errorf("OptIn(%q) = %v", value, got)
		}
	}
	if OptIn(nil) || !OptIn([]string{"no-store", "semantic"}) {
		t.Error("several header lines are not handled")
	}
}

func TestConcurrentUse(t *testing.T) {
	c := New(&wordEmbedder{}, newStore(t), &gauges{})
	settings := settings
	settings.MaxEntries = 10
	var group sync.WaitGroup
	for worker := range 8 {
		group.Go(func() {
			for i := range 200 {
				s := scope
				s.Project = fmt.Sprint(rand.IntN(3))
				query := c.Query(s, settings, chat(fmt.Sprintf("user: question %d", rand.IntN(30))), false)
				if _, _, err := query.Lookup(t.Context()); err != nil {
					t.Error(err)
				}
				if err := query.Store(t.Context(), []byte("answer")); err != nil {
					t.Error(err)
				}
				if worker == 0 && i%50 == 0 {
					c.Purge("1", "")
				}
			}
		})
	}
	group.Wait()
	if got := c.index.size(); got > 30 {
		t.Fatalf("%d questions", got)
	}
}

func BenchmarkLookup(b *testing.B) {
	for _, count := range []int{100, 5000} {
		for _, dimensions := range []int{1536, 3072} {
			b.Run(fmt.Sprintf("%dx%d", count, dimensions), func(b *testing.B) {
				random := rand.New(rand.NewPCG(1, 2))
				vector := func(context.Context, string) ([]float32, error) {
					v := make([]float32, dimensions)
					for i := range v {
						v[i] = random.Float32() - 0.5
					}
					return v, nil
				}
				c := New(&wordEmbedder{embed: vector}, newStore(b), nil)
				settings := settings
				settings.MaxEntries = count
				for i := range count {
					query := c.Query(scope, settings, chat(fmt.Sprintf("user: %d", i)), false)
					_, _, _ = query.Lookup(context.Background())
					if err := query.Store(context.Background(), []byte("answer")); err != nil {
						b.Fatal(err)
					}
				}
				query, _ := vector(context.Background(), "")
				query, _ = normalize(query)
				question := c.Query(scope, settings, chat("user: x"), false).question
				for b.Loop() {
					c.index.best(scope, question, query, 0.9, time.Now())
				}
			})
		}
	}
}
