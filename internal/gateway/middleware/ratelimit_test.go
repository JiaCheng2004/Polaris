package middleware

import (
	"context"
	"errors"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/mcp"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/gin-gonic/gin"
)

type fakeRateCache struct {
	mu           sync.Mutex
	counts       map[string]int64
	incErr       error
	checkContext bool
	kept         time.Duration // how long the last count is kept
}

func newFakeRateCache() *fakeRateCache { return &fakeRateCache{counts: map[string]int64{}} }

func (f *fakeRateCache) IncrementWithin(ctx context.Context, key string, limit int64, ttl time.Duration) (int64, bool, error) {
	if f.incErr != nil {
		return 0, false, f.incErr
	}
	if f.checkContext && ctx.Err() != nil {
		return 0, false, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kept = ttl
	if f.counts[key] >= limit {
		return f.counts[key], false, nil
	}
	f.counts[key]++
	return f.counts[key], true, nil
}

func (f *fakeRateCache) Get(_ context.Context, key string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.counts[key]
	if !ok {
		return "", false, nil
	}
	return strconv.FormatInt(v, 10), true, nil
}

func (f *fakeRateCache) Set(context.Context, string, string, time.Duration) error { return nil }
func (f *fakeRateCache) SetBounded(context.Context, string, string, string, time.Duration, int) error {
	return nil
}
func (f *fakeRateCache) Ping(context.Context) error { return nil }
func (f *fakeRateCache) Close() error               { return nil }

func newRateLimitEngine(limiter cache.Cache, failMode, rate string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	cfg := config.Default()
	cfg.Cache.RateLimit.Enabled = true
	cfg.Cache.RateLimit.FailMode = failMode
	holder := gwruntime.NewHolder(&cfg, nil)
	rec := metrics.NewRecorder()
	r := gin.New()
	r.Use(func(c *gin.Context) {
		SetRuntimeSnapshot(c, holder.Current())
		SetAuthContext(c, AuthContext{KeyID: "k", RateLimit: rate})
		c.Next()
	})
	r.GET("/metrics", gin.WrapH(rec.Handler()))
	r.Use(RateLimit(holder, limiter, nil, rec))
	r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })
	return r
}

func wantMetric(t *testing.T, r *gin.Engine, line string) {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(w.Body.String(), "\n"+line+"\n") {
		t.Errorf("the metrics lack %s", line)
	}
}

func fire(r *gin.Engine) int {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	return w.Code
}

func TestRateLimitSlidingWindow(t *testing.T) {
	limiter := newFakeRateCache()
	r := newRateLimitEngine(limiter, "open", "3/min")
	for i := 1; i <= 3; i++ {
		if code := fire(r); code != http.StatusOK {
			t.Fatalf("request %d = %d, want 200", i, code)
		}
	}
	if code := fire(r); code != http.StatusTooManyRequests {
		t.Fatalf("4th request = %d, want 429", code)
	}
	wantMetric(t, r, `polaris_rate_limit_hits_total{operation="requests"} 1`)
	if limiter.kept != 2*time.Minute {
		t.Errorf("a count is kept for %s, but the next window needs it, too", limiter.kept)
	}
}

// Callers learn how many more requests have room, and when to come back.
func TestRateLimitHeaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		engine := newRateLimitEngine(newFakeRateCache(), "open", "2/min")
		time.Sleep(time.Minute - elapsedInWindow(time.Minute, time.Now()) + 15*time.Second)
		for i, want := range []struct {
			status                int
			remaining, retryAfter string
		}{
			{http.StatusOK, "1", ""},
			{http.StatusOK, "0", ""},
			// Half of the next minute has to pass until the two requests of this one weigh one.
			{http.StatusTooManyRequests, "0", "75"},
		} {
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
			remaining, retryAfter := w.Header().Get("X-RateLimit-Remaining"), w.Header().Get("Retry-After")
			if w.Code != want.status || remaining != want.remaining || retryAfter != want.retryAfter {
				t.Errorf("request %d: %d, remaining %q, retry after %q, want %+v", i+1, w.Code, remaining, retryAfter, want)
			}
		}
	})
}

func TestRateLimitFailOpenDegradesToLocal(t *testing.T) {
	limiter := newFakeRateCache()
	limiter.incErr = errors.New("redis down")
	r := newRateLimitEngine(limiter, "open", "2/min")

	// Fail-open degrades to the local counter — still enforces (not unlimited).
	if code := fire(r); code != http.StatusOK {
		t.Fatalf("1st = %d, want 200", code)
	}
	if code := fire(r); code != http.StatusOK {
		t.Fatalf("2nd = %d, want 200", code)
	}
	if code := fire(r); code != http.StatusTooManyRequests {
		t.Fatalf("3rd = %d, want 429 (local fallback enforces)", code)
	}
	wantMetric(t, r, `polaris_rate_limit_degraded_total{action="fallback",mode="open"} 3`)
}

func TestRateLimitFailClosed(t *testing.T) {
	limiter := newFakeRateCache()
	limiter.incErr = errors.New("redis down")
	r := newRateLimitEngine(limiter, "closed", "10/min")

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("fail-closed status = %d, want 503", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("fail-closed missing Retry-After")
	}
	wantMetric(t, r, `polaris_rate_limit_degraded_total{action="rejected",mode="closed"} 1`)
}

// A damaged limit of a stored key must not turn into no limit at all.
func TestRateLimitRejectsAnUnreadableLimit(t *testing.T) {
	for _, failMode := range []string{"open", "closed"} {
		for _, rate := range []string{"lots", "0/min", "60", "60/year", " "} {
			limiter := newFakeRateCache()
			w := httptest.NewRecorder()
			newRateLimitEngine(limiter, failMode, rate).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
			if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"code":"rate_limit_invalid"`) {
				t.Errorf("%s, %q: %d %s", failMode, rate, w.Code, w.Body)
			}
			if len(limiter.counts) != 0 {
				t.Errorf("%s, %q: counts = %v", failMode, rate, limiter.counts)
			}
		}
	}
}

// stuckRateCache answers only when the caller gives up.
type stuckRateCache struct{ fakeRateCache }

func (*stuckRateCache) Get(ctx context.Context, _ string) (string, bool, error) {
	select {
	case <-ctx.Done():
		return "", false, ctx.Err()
	case <-time.After(10 * time.Second):
		return "", false, errors.New("the limiter was called without a deadline")
	}
}

func TestRateLimitDoesNotWaitForAStuckLimiter(t *testing.T) {
	for failMode, want := range map[string]int{"open": http.StatusOK, "closed": http.StatusServiceUnavailable} {
		started := time.Now()
		w := httptest.NewRecorder()
		newRateLimitEngine(&stuckRateCache{}, failMode, "10/day").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
		if waited := time.Since(started); w.Code != want || waited > 4*limiterTimeout {
			t.Errorf("%s: status %d after %s, want %d", failMode, w.Code, waited, want)
		}
		if failMode == "closed" && w.Header().Get("Retry-After") != "5" {
			t.Errorf("Retry-After = %q", w.Header().Get("Retry-After"))
		}
	}
}

// Leaving early must not save a caller from being counted.
func TestRateLimitCountsCallersThatLeft(t *testing.T) {
	limiter := newFakeRateCache()
	limiter.checkContext = true
	r := newRateLimitEngine(limiter, "closed", "2/min")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i, want := range []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/x", nil))
		if w.Code != want {
			t.Errorf("request %d = %d, want %d", i+1, w.Code, want)
		}
	}
}

func TestLimiterWeighsThePreviousWindow(t *testing.T) {
	for second, room := range map[int64]int64{120: 2, 134: 3, 135: 4, 150: 6, 179: 9} {
		limiter := newFakeRateCache()
		limiter.counts["k:60"] = 8
		got, err := askLimiter(context.Background(), limiter, "k", 10, time.Minute, time.Unix(second, 0))
		if want := (verdict{admitted: true, remaining: room - 1}); err != nil || got != want || limiter.counts["k:120"] != 1 {
			t.Errorf("second %d: %+v, %v, want %+v; counts = %v", second, got, err, want, limiter.counts)
		}
	}
	for name, stored := range map[string]cache.Cache{"no answer": failingRateStore{}, "no number": failingRateStore{value: "many"}} {
		if _, err := askLimiter(context.Background(), stored, "k", 10, time.Minute, time.Now()); err == nil {
			t.Errorf("%s: the limiter guessed", name)
		}
	}
}

type failingRateStore struct {
	cache.Cache
	value string
}

func (s failingRateStore) Get(context.Context, string) (string, bool, error) {
	if s.value != "" {
		return s.value, true, nil
	}
	return "", false, errors.New("no answer")
}

func (failingRateStore) IncrementWithin(context.Context, string, int64, time.Duration) (int64, bool, error) {
	return 1, true, nil
}

// Whoever waits as long as they are told gets served, and whoever comes a second earlier
// does not, whatever happened before.
func TestRetryAfterIsExact(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for round := range 300 {
		limit, window := 1+random.Int64N(20), time.Duration(10+random.IntN(200))*time.Second
		store, now := newLocalLikeStore(), time.Unix(1_800_000_000+random.Int64N(1_000_000), 0)
		for range 60 {
			answer, err := askLimiter(context.Background(), store, "k", limit, window, now)
			if err != nil {
				t.Fatal(err)
			}
			if answer.admitted {
				if answer.remaining < 0 || answer.remaining >= limit {
					t.Fatalf("round %d: %+v at a limit of %d", round, answer, limit)
				}
				now = now.Add(time.Duration(random.Int64N(int64(window) / limit)))
				continue
			}
			told := time.Duration(math.Ceil(answer.wait.Seconds())) * time.Second
			if answer.wait <= 0 || told > 2*window {
				t.Fatalf("round %d: told to wait %s in a window of %s", round, answer.wait, window)
			}
			if early, _ := askLimiter(context.Background(), store.copy(), "k", limit, window, now.Add(answer.wait-time.Second)); told > time.Second && early.admitted {
				t.Fatalf("round %d: served a second before the %s", round, answer.wait)
			}
			now = now.Add(told)
			if after, _ := askLimiter(context.Background(), store, "k", limit, window, now); !after.admitted {
				t.Fatalf("round %d: refused after the %s (limit %d, window %s)", round, told, limit, window)
			}
		}
	}
}

// localLikeStore counts without looking at the clock, since the test has its own.
type localLikeStore struct{ fakeRateCache }

func newLocalLikeStore() *localLikeStore {
	return &localLikeStore{fakeRateCache{counts: map[string]int64{}}}
}

func (s *localLikeStore) copy() *localLikeStore {
	return &localLikeStore{fakeRateCache{counts: maps.Clone(s.counts)}}
}

// A caller who asks a little too often gets what the limit allows, not nothing.
func TestRefusedRequestsDoNotCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		engine := newRateLimitEngine(newFakeRateCache(), "open", "60/min")
		time.Sleep(time.Minute - elapsedInWindow(time.Minute, time.Now()))
		for minute := range 5 {
			served := 0
			for range 120 {
				if fire(engine) == http.StatusOK {
					served++
				}
				time.Sleep(time.Minute / 120)
			}
			if served < 55 || served > 60 {
				t.Errorf("minute %d: %d requests were served", minute, served)
			}
		}
	})
}

func TestCallersWithATokenHaveTheirOwnLimit(t *testing.T) {
	limiter := newFakeRateCache()
	cfg := config.Default()
	holder := gwruntime.NewHolder(&cfg, nil)
	for _, claims := range []mcp.Claims{
		{Issuer: "https://one.example", Subject: "alice"}, {Issuer: "https://one.example", Subject: "bob"}, {Issuer: "https://two.example", Subject: "bob"},
	} {
		engine := gin.New()
		engine.Use(func(c *gin.Context) {
			SetRuntimeSnapshot(c, holder.Current())
			auth := authContextFromClaims(claims)
			auth.RateLimit = "1/min"
			SetAuthContext(c, auth)
		}, RateLimit(holder, limiter, nil, nil))
		engine.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })
		if code := fire(engine); code != http.StatusOK {
			t.Errorf("%+v: %d", claims, code)
		}
	}
}

func TestRateLimitBucketSelection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		method, path, want string
	}{
		{http.MethodPost, "/v1/files", "files_upload"},
		{http.MethodGet, "/v1/files/abc/content", "files_read"},
		{http.MethodPost, "/v1/chat/completions", "requests"},
	}
	for _, tc := range cases {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(tc.method, tc.path, nil)
		if got := rateLimitBucket(c); got != tc.want {
			t.Fatalf("%s %s => %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
}

// Requests that arrive together cannot all take the last place.
func TestRateLimitConcurrent(t *testing.T) {
	memory := cache.NewMemory()
	defer func() { _ = memory.Close() }()
	engine := newRateLimitEngine(memory, "open", "1000/day")
	var requests sync.WaitGroup
	var served atomic.Int64
	for range 40 {
		requests.Go(func() {
			for range 30 {
				if fire(engine) == http.StatusOK {
					served.Add(1)
				}
			}
		})
	}
	requests.Wait()
	if served.Load() != 1000 {
		t.Errorf("%d requests were served, want 1000", served.Load())
	}
}
