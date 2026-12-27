package middleware

import (
	"cmp"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

type fakeIdemStore struct {
	mu sync.Mutex
	m  map[string]store.IdempotencyKey
}

func newFakeIdemStore() *fakeIdemStore {
	return &fakeIdemStore{m: map[string]store.IdempotencyKey{}}
}

func (f *fakeIdemStore) key(k, p, e string) string { return k + "\x00" + p + "\x00" + e }

func (f *fakeIdemStore) CheckIdempotencyKey(_ context.Context, k, p, e string) (*store.IdempotencyKey, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.m[f.key(k, p, e)]
	if !ok {
		return nil, false, nil
	}
	return &rec, true, nil
}

func (f *fakeIdemStore) PutIdempotencyKey(_ context.Context, rec store.IdempotencyKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.key(rec.Key, rec.Owner, rec.Endpoint)
	if _, exists := f.m[k]; !exists { // DO NOTHING semantics
		f.m[k] = rec
	}
	return nil
}

func newIdemTestEngine(st EvaluationIdempotencyStore, calls *int) *gin.Engine {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	holder := gwruntime.NewHolder(&cfg, nil)
	r := gin.New()
	r.POST("/job",
		func(c *gin.Context) {
			SetRuntimeSnapshot(c, holder.Current())
			SetAuthContext(c, AuthContext{KeyID: cmp.Or(c.GetHeader("X-Test-Key"), "key_alice")})
			c.Next()
		},
		Idempotency(holder, st, nil, "/v1/job", nil),
		func(c *gin.Context) {
			*calls++
			c.JSON(http.StatusOK, gin.H{"id": "job-1", "n": *calls})
		},
	)
	return r
}

func doIdem(r *gin.Engine, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/job", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestIdempotencyReplaysStoredResponse(t *testing.T) {
	calls := 0
	r := newIdemTestEngine(newFakeIdemStore(), &calls)

	w1 := doIdem(r, "abc", `{"x":1}`)
	if w1.Code != http.StatusOK {
		t.Fatalf("first status = %d", w1.Code)
	}
	w2 := doIdem(r, "abc", `{"x":1}`)
	if w2.Code != http.StatusOK {
		t.Fatalf("replay status = %d", w2.Code)
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times, want 1 (second must replay)", calls)
	}
	if w2.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatal("replay missing Idempotency-Replayed header")
	}
	if w1.Body.String() != w2.Body.String() {
		t.Fatalf("replay body %q != original %q", w2.Body.String(), w1.Body.String())
	}
}

func TestIdempotencyMismatchReturns409(t *testing.T) {
	calls := 0
	r := newIdemTestEngine(newFakeIdemStore(), &calls)

	if w := doIdem(r, "abc", `{"x":1}`); w.Code != http.StatusOK {
		t.Fatalf("first status = %d", w.Code)
	}
	w := doIdem(r, "abc", `{"x":2}`) // same key, different body
	if w.Code != http.StatusConflict {
		t.Fatalf("mismatch status = %d, want 409", w.Code)
	}
	if !strings.Contains(w.Body.String(), "idempotency_key_reuse") {
		t.Fatalf("409 body missing code: %s", w.Body.String())
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times on mismatch, want 1", calls)
	}
}

// Two users of a gateway may both call their first submission "1".
func TestIdempotencyKeysBelongToACredential(t *testing.T) {
	calls := 0
	engine := newIdemTestEngine(newFakeIdemStore(), &calls)
	for i, user := range []string{"key_alice", "key_bob"} {
		request := httptest.NewRequest(http.MethodPost, "/job", strings.NewReader(`{"x":1}`))
		request.Header.Set("Idempotency-Key", "1")
		request.Header.Set("X-Test-Key", user)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Header().Get("Idempotency-Replayed") != "" || calls != i+1 {
			t.Errorf("%s: %d %v after %d calls: %s", user, response.Code, response.Header(), calls, response.Body)
		}
	}
}

func TestIdempotencyNoHeaderPassesThrough(t *testing.T) {
	calls := 0
	r := newIdemTestEngine(newFakeIdemStore(), &calls)
	doIdem(r, "", `{"x":1}`)
	doIdem(r, "", `{"x":1}`)
	if calls != 2 {
		t.Fatalf("handler ran %d times without a key, want 2 (no idempotency)", calls)
	}
}

func TestIdempotencyConcurrentDuplicatesCollapse(t *testing.T) {
	calls := 0
	var callMu sync.Mutex
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	holder := gwruntime.NewHolder(&cfg, nil)
	st := newFakeIdemStore()
	r := gin.New()
	r.POST("/job",
		func(c *gin.Context) {
			SetRuntimeSnapshot(c, holder.Current())
			SetAuthContext(c, AuthContext{KeyID: cmp.Or(c.GetHeader("X-Test-Key"), "key_alice")})
			c.Next()
		},
		Idempotency(holder, st, nil, "/v1/job", nil),
		func(c *gin.Context) {
			callMu.Lock()
			calls++
			callMu.Unlock()
			time.Sleep(10 * time.Millisecond)
			c.JSON(http.StatusOK, gin.H{"id": "job-1"})
		},
	)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			doIdem(r, "same", `{"x":1}`)
		})
	}
	wg.Wait()
	if calls != 1 {
		t.Fatalf("concurrent duplicates ran the handler %d times, want 1", calls)
	}
}

func TestIdempotencyRefusesOversizedBodies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	holder := gwruntime.NewHolder(&cfg, nil)
	engine := gin.New()
	cfg.Server.MaxBodyBytes = 8
	engine.POST("/job",
		BodyLimit(holder),
		Idempotency(holder, newFakeIdemStore(), nil, "/v1/job", nil),
		func(*gin.Context) { t.Error("the handler ran without the whole body") },
	)
	request := httptest.NewRequest(http.MethodPost, "/job", strings.NewReader(`{"model":"too long"}`))
	request.Header.Set("Idempotency-Key", "key")
	request.ContentLength = -1 // unknown, so the body has to be read to find out
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	assertErrorCode(t, response, http.StatusRequestEntityTooLarge, "request_body_too_large")
}

func TestIdempotencyDuplicatesDoNotWaitForever(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	holder := gwruntime.NewHolder(&cfg, nil)
	started, finish := make(chan struct{}), make(chan struct{})
	engine := gin.New()
	engine.POST("/job", Idempotency(holder, newFakeIdemStore(), nil, "/v1/job", nil), func(c *gin.Context) {
		close(started)
		<-finish
		c.JSON(http.StatusOK, gin.H{"id": "job-1"})
	})
	send := func(ctx context.Context) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/job", strings.NewReader(`{}`))
		request.Header.Set("Idempotency-Key", "same")
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		return response
	}
	first := make(chan *httptest.ResponseRecorder)
	go func() { first <- send(t.Context()) }()
	<-started

	late, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	duplicate := send(late)
	assertErrorCode(t, duplicate, http.StatusConflict, "idempotency_in_progress")
	if duplicate.Header().Get("Retry-After") != "1" {
		t.Errorf("Retry-After = %q", duplicate.Header().Get("Retry-After"))
	}
	gone, leave := context.WithCancel(t.Context())
	leave()
	assertErrorCode(t, send(gone), 499, "client_disconnected")

	close(finish)
	if response := <-first; response.Code != http.StatusOK {
		t.Errorf("first response = %d %s", response.Code, response.Body)
	}
	if replay := send(t.Context()); replay.Header().Get("Idempotency-Replayed") != "true" {
		t.Errorf("replay = %d %v", replay.Code, replay.Header())
	}
}

func TestKeyLocksForgetUnusedKeys(t *testing.T) {
	locks := newKeyLocks()
	first, err := locks.acquire(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	other, err := locks.acquire(t.Context(), "b")
	if err != nil {
		t.Fatal("another key must not wait")
	}
	first()
	other()
	if len(locks.locks) != 0 {
		t.Errorf("%d keys are left", len(locks.locks))
	}
}
