// Package semcache answers a chat request with the stored answer to an earlier
// request that asked nearly the same. The recent turns of two requests are compared
// by the cosine similarity of their embeddings. Everything else, such as the system
// prompt, older turns and sampling settings, must be equal.
//
// The questions are kept in this process and the answers in the response cache.
// Both are bounded. While the embedding model fails, lookups pause and requests go
// to their provider.
package semcache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const (
	// keyVersion changes when questions or answers are stored differently.
	keyVersion = "polaris.semantic-cache.v3"
	// answerNamespace is the bounded namespace of the answers in the AnswerStore.
	answerNamespace = "semcache"
	// maxAnswerBytes bounds one stored answer.
	maxAnswerBytes = 1 << 20
	// embedTimeout bounds the time that a lookup can add to a request.
	embedTimeout = 5 * time.Second
)

// Embedder turns text into a vector with the named embedding model.
type Embedder interface {
	Embed(ctx context.Context, model, text string) ([]float32, error)
}

// AnswerStore keeps the answers. The cache of the gateway implements it.
type AnswerStore interface {
	Get(ctx context.Context, key string) (string, bool, error)
	SetBounded(ctx context.Context, namespace, key, value string, ttl time.Duration, maxEntries int) error
}

// MetricsSink receives the package's metrics.
type MetricsSink interface {
	IncCacheEvent(status, provider string)
	ObserveSemanticSimilarity(score float64)
	SetSemcacheDegraded(degraded bool)
}

type noMetrics struct{}

func (noMetrics) IncCacheEvent(string, string)      {}
func (noMetrics) ObserveSemanticSimilarity(float64) {}
func (noMetrics) SetSemcacheDegraded(bool)          {}

// Verdict is the outcome of a lookup, as the X-Polaris-Cache header shows it.
type Verdict string

const (
	VerdictHit      Verdict = "hit-semantic"
	VerdictMiss     Verdict = "miss"
	VerdictBypass   Verdict = "bypass"   // the request is not eligible
	VerdictDegraded Verdict = "degraded" // the embedding model does not work
)

// Settings are the configured limits. A zero means zero and not a default: with
// MaxTemperature 0, only requests with temperature 0 are eligible.
type Settings struct {
	EmbeddingModel string
	Threshold      float64       // lowest cosine similarity of a hit
	TTL            time.Duration // how long an answer can be used
	MaxEntries     int           // stored questions for one Scope
	MaxTurns       int           // recent user and assistant messages that are compared by similarity
	MaxTemperature float64
}

// Scope says to whom an answer belongs and who gave it. Requests share answers only
// if all fields are equal.
type Scope struct {
	// Project is the project of the caller. It can be empty in evaluation.
	Project string
	// Policy identifies everything else outside the request that decides who may
	// see an answer or what it says: the credential, its permissions, the guardrail
	// and routing policies and the configuration of the providers. It is required.
	Policy string
	// Provider and Model name the resolved model. Model is required.
	Provider, Model string
}

// Cache finds and stores answers. It is safe for concurrent use. A nil Cache is
// disabled.
type Cache struct {
	embedder Embedder
	answers  AnswerStore
	metrics  MetricsSink
	index    index
	health   health

	// Tests replace these.
	maxEntries int
	now        func() time.Time
}

// New returns a Cache. Without an embedder or a store it is disabled.
func New(embedder Embedder, answers AnswerStore, metrics MetricsSink) *Cache {
	if embedder == nil || answers == nil {
		return nil
	}
	if metrics == nil {
		metrics = noMetrics{}
	}
	return &Cache{embedder: embedder, answers: answers, metrics: metrics, maxEntries: maxEntries, now: time.Now}
}

// Purge forgets the stored questions of a project, of a model or of both; an empty
// name stands for all. It returns how many there were.
func (c *Cache) Purge(project, model string) int {
	if c == nil {
		return 0
	}
	return c.index.purge(project, model)
}

// Query is an eligible request. A nil Query stands for a request that is not: its
// Lookup bypasses the cache and its Store does nothing. A Query belongs to one
// request and is not safe for concurrent use.
type Query struct {
	cache    *Cache
	scope    Scope
	settings Settings
	question [sha256.Size]byte // hash of everything that must be equal
	text     string            // what is compared by similarity
	vector   []float32         // of text; set by Lookup
}

// Query prepares the lookup for a request, or returns nil if the request is not
// eligible. The request must be as it goes to the provider, after guardrails
// redacted it, and still name the model that the caller asked for: policies can
// differ between two names of one model.
//
// Eligible are unary requests with plain text only and without tools, a response
// format or stop sequences. Their temperature must be given and not exceed the
// configured maximum, unless the caller opted in: a missing temperature means the
// default of the provider, which is usually high.
func (c *Cache) Query(scope Scope, settings Settings, req *modality.ChatRequest, optIn bool) *Query {
	if c == nil || req == nil || scope.Policy == "" || scope.Model == "" {
		return nil
	}
	if settings.EmbeddingModel == "" || settings.TTL <= 0 || settings.MaxEntries <= 0 {
		return nil
	}
	if req.Stream || len(req.Tools) > 0 || req.ResponseFormat != nil || len(req.Stop) > 0 {
		return nil
	}
	if !optIn && (req.Temperature == nil || *req.Temperature > settings.MaxTemperature) {
		return nil
	}
	text, rest, ok := splitRecentTurns(req, settings.MaxTurns)
	if !ok {
		return nil
	}
	question, err := json.Marshal(struct {
		Version, EmbeddingModel string
		Threshold               float64
		Request                 modality.ChatRequest
	}{keyVersion, settings.EmbeddingModel, settings.Threshold, rest})
	if err != nil {
		return nil
	}
	return &Query{cache: c, scope: scope, settings: settings, question: sha256.Sum256(question), text: text}
}

// splitRecentTurns separates the text of the last maxTurns user and assistant
// messages from the rest of the request. The rest keeps every other field, so that
// no difference between two requests goes unnoticed. Only the metadata is left out:
// it has no influence on the answer.
func splitRecentTurns(req *modality.ChatRequest, maxTurns int) (text string, rest modality.ChatRequest, ok bool) {
	rest = *req
	rest.Metadata = nil
	rest.Messages = slices.Clone(req.Messages)
	var turns []string
	for i := len(rest.Messages) - 1; i >= 0; i-- {
		message := &rest.Messages[i]
		if message.Content.Text == nil || len(message.Content.Parts) > 0 {
			return "", rest, false
		}
		switch message.Role {
		case "system":
		case "user", "assistant":
			if len(turns) < maxTurns {
				turns = append(turns, message.Role+": "+*message.Content.Text)
				message.Content = modality.NewTextContent("")
			}
		default:
			return "", rest, false
		}
	}
	slices.Reverse(turns)
	return strings.Join(turns, "\n"), rest, len(turns) > 0
}

// Lookup returns the stored answer to a similar question. With any verdict but
// VerdictHit the request has to go to its provider; an error then says why the
// cache could not help.
func (q *Query) Lookup(ctx context.Context) ([]byte, Verdict, error) {
	if q == nil {
		return nil, VerdictBypass, nil
	}
	c := q.cache
	if c.health.paused(c.now()) {
		return nil, VerdictDegraded, nil
	}
	vector, err := c.embed(ctx, q.settings.EmbeddingModel, q.text)
	if ctx.Err() == nil { // A cancelled request says nothing about the embedding model.
		c.health.record(err == nil, c.now(), c.metrics)
	}
	if err != nil {
		return nil, VerdictDegraded, fmt.Errorf("semantic cache: embedding: %w", err)
	}
	q.vector = vector
	answer, score, err := q.find(ctx)
	if answer == "" {
		c.metrics.IncCacheEvent("miss", q.scope.Provider)
		return nil, VerdictMiss, err
	}
	c.metrics.ObserveSemanticSimilarity(score)
	c.metrics.IncCacheEvent("hit-semantic", q.scope.Provider)
	return []byte(answer), VerdictHit, nil
}

func (q *Query) find(ctx context.Context) (answer string, score float64, err error) {
	c := q.cache
	key, score := c.index.best(q.scope, q.question, q.vector, q.settings.Threshold, c.now())
	if key == "" {
		return "", 0, nil
	}
	answer, found, err := c.answers.Get(ctx, key)
	if err != nil {
		return "", 0, fmt.Errorf("semantic cache: read the answer: %w", err)
	}
	if !found {
		c.index.remove(q.scope, key)
	}
	return answer, score, nil
}

// Store keeps the answer of the model named in the Scope. It uses the embedding of
// the Lookup before it, and does nothing if that failed.
func (q *Query) Store(ctx context.Context, answer []byte) error {
	if q == nil || q.vector == nil || len(answer) == 0 || len(answer) > maxAnswerBytes {
		return nil
	}
	c, key := q.cache, q.answerKey()
	total := max(c.maxEntries, q.settings.MaxEntries)
	if err := c.answers.SetBounded(ctx, answerNamespace, key, string(answer), q.settings.TTL, total); err != nil {
		return fmt.Errorf("semantic cache: store the answer: %w", err)
	}
	now := c.now()
	stored := &entry{question: q.question, vector: q.vector, answer: key, expires: now.Add(q.settings.TTL)}
	c.index.add(q.scope, stored, q.settings.MaxEntries, total, now)
	return nil
}

// answerKey names the answer in the store, which other processes and projects use
// too. Quoting every string keeps the fields apart.
func (q *Query) answerKey() string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %x %q", q.scope, q.question, q.text))
	return answerNamespace + ":" + hex.EncodeToString(sum[:])
}

// embed calls the embedding model with its own time limit and its own budget of
// network attempts. The request needs its attempts for its provider.
func (c *Cache) embed(ctx context.Context, model, text string) ([]float32, error) {
	scoped, release := execution.WithChildScope(ctx)
	defer release()
	limited, cancel := context.WithTimeout(scoped, embedTimeout)
	defer cancel()
	vector, err := c.embedder.Embed(limited, model, text)
	if err != nil {
		return nil, err
	}
	return normalize(vector)
}

// normalize returns the vector scaled to length 1, so that the dot product of two
// of them is their cosine similarity.
func normalize(vector []float32) ([]float32, error) {
	var sum float64
	for _, x := range vector {
		sum += float64(x) * float64(x)
	}
	if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return nil, errors.New("the vector has no direction")
	}
	length := math.Sqrt(sum)
	scaled := make([]float32, len(vector))
	for i, x := range vector {
		scaled[i] = float32(float64(x) / length)
	}
	return scaled, nil
}

// OptIn reports whether the values of an X-Polaris-Cache-Control header ask for the
// semantic cache in spite of the temperature.
func OptIn(values []string) bool {
	return slices.ContainsFunc(values, func(value string) bool {
		return slices.ContainsFunc(strings.Split(value, ","), func(directive string) bool {
			return strings.EqualFold(strings.TrimSpace(directive), "semantic")
		})
	})
}
