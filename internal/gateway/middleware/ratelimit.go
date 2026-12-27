package middleware

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/gateway/metrics"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/JiaCheng2004/Polaris/internal/obs"
	"github.com/JiaCheng2004/Polaris/internal/store/cache"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
)

// limiterTimeout is how long the limiter may hold up a request. A limiter that
// needs longer counts as unavailable.
const limiterTimeout = 500 * time.Millisecond

// limiterRetryAfter is what a caller is told to wait when the limiter is down.
// The window of the limit, which can be a day, says nothing about an outage.
const limiterRetryAfter = 5 * time.Second

// RateLimit counts the requests of each key in a sliding window and rejects
// those over the limit of the key. Keys without a limit of their own get the
// default limit. Rejected requests do not count, or a busy caller would never
// be served again.
func RateLimit(holder *gwruntime.Holder, limiter cache.Cache, logger *slog.Logger, recorder *metrics.Recorder) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}
	fallback := cache.NewMemory() // while the limiter is down and may fail open

	return func(c *gin.Context) {
		ctx, span := obs.StartInternalSpan(c.Request.Context(), "rate_limit.evaluate")
		defer span.End()
		c.Request = c.Request.WithContext(ctx)

		snapshot := RuntimeSnapshot(c, holder)
		if snapshot == nil {
			httputil.WriteError(c, apierror.NewError(http.StatusServiceUnavailable, "internal_error", "runtime_unavailable", "", "Runtime configuration is unavailable."))
			return
		}
		settings := snapshot.Config.Cache.RateLimit
		auth := GetAuthContext(c)
		rate := cmp.Or(auth.RateLimit, settings.Default)
		if !settings.Enabled || limiter == nil || rate == "" {
			c.Next()
			return
		}
		limit, window, err := config.ParseRateLimit(rate)
		if err != nil {
			// The limit of a stored key can be damaged. Serving the request would
			// turn that into no limit at all.
			logger.Error("rate limit of an API key cannot be read", "request_id", GetRequestID(c), "key_id", auth.KeyID, "error", err)
			httputil.WriteError(c, apierror.NewError(http.StatusInternalServerError, "internal_error", "rate_limit_invalid", "", "The rate limit of this API key is invalid."))
			return
		}

		// The request counts even if its caller has gone away, and a caller that
		// goes away must not look like a limiter that is down.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limiterTimeout)
		defer cancel()
		bucket, now := rateLimitBucket(c), time.Now()
		key := "ratelimit:" + bucket + ":" + auth.KeyID
		verdict, err := askLimiter(ctx, limiter, key, limit, window, now)
		switch {
		case err != nil && strings.EqualFold(strings.TrimSpace(settings.FailMode), "closed"):
			// Strict: reject rather than risk unbounded traffic (and provider
			// spend) while the limiter is down.
			logger.Warn("rate limit primary unavailable, failing closed", "request_id", GetRequestID(c), "error", err)
			recorder.IncRateLimitDegraded("closed", "rejected")
			setRetryAfter(c, limiterRetryAfter)
			httputil.WriteError(c, apierror.NewError(http.StatusServiceUnavailable, "rate_limit_error", "rate_limiter_unavailable", "", "Rate limiter is temporarily unavailable."))
			return
		case err != nil:
			// Open (default): count in this process, which cannot fail.
			logger.Warn("rate limit primary unavailable, degrading to local counting", "request_id", GetRequestID(c), "error", err)
			recorder.IncRateLimitDegraded("open", "fallback")
			verdict, _ = askLimiter(ctx, fallback, key, limit, window, now)
		}

		c.Header("X-RateLimit-Remaining", strconv.FormatInt(verdict.remaining, 10))
		if !verdict.admitted {
			span.SetAttributes(
				attribute.String("polaris.key_id", auth.KeyID),
				attribute.Bool("polaris.rate_limit.denied", true),
			)
			setRetryAfter(c, verdict.wait)
			recorder.IncRateLimit(bucket)
			httputil.WriteError(c, apierror.NewError(http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded", "", "Rate limit exceeded."))
			return
		}

		c.Next()
	}
}

// verdict is the answer of the limiter to one request.
type verdict struct {
	admitted  bool
	remaining int64         // how many more requests have room now
	wait      time.Duration // until a refused request has room, if no other takes it
}

// askLimiter counts the request if there is room for it. Of the last window, one part lies
// in the current fixed window. The other one is estimated from the total of the window
// before.
func askLimiter(ctx context.Context, store cache.Cache, key string, limit int64, window time.Duration, now time.Time) (verdict, error) {
	elapsed := elapsedInWindow(window, now)
	start := now.Add(-elapsed).Unix()
	var previous int64
	raw, found, err := store.Get(ctx, fmt.Sprintf("%s:%d", key, start-int64(window.Seconds())))
	if err == nil && found {
		previous, err = strconv.ParseInt(raw, 10, 64)
	}
	if err != nil {
		return verdict{}, err
	}
	past := float64(previous) * (1 - float64(elapsed)/float64(window))
	room := int64(math.Floor(float64(limit) - past + 1e-9)) // makes up for rounding errors
	current, admitted, err := store.IncrementWithin(ctx, fmt.Sprintf("%s:%d", key, start), room, 2*window)
	if err != nil || admitted {
		return verdict{admitted: true, remaining: room - current}, err
	}
	return verdict{wait: untilRoom(limit, current, previous, window) - elapsed}, nil
}

// untilRoom returns how long after the beginning of the current fixed window there is room
// for one more request.
func untilRoom(limit, current, previous int64, window time.Duration) time.Duration {
	if current < limit {
		return untilWeight(previous, limit-1-current, window)
	}
	// Not before the next window, where the requests of this one are the previous ones.
	return window + untilWeight(current, limit-1, window)
}

// untilWeight returns how much of a window passes until count requests in the one before
// weigh no more than room.
func untilWeight(count, room int64, window time.Duration) time.Duration {
	return time.Duration(float64(window) * (1 - float64(room)/float64(count)))
}

// elapsedInWindow returns the time since the current fixed window began. Windows
// begin at multiples of their length since the Unix epoch, so every replica
// counts in the same ones.
func elapsedInWindow(window time.Duration, now time.Time) time.Duration {
	return time.Duration(now.UnixNano() % int64(window))
}

func setRetryAfter(c *gin.Context, wait time.Duration) {
	c.Header("Retry-After", strconv.FormatInt(max(1, int64(math.Ceil(wait.Seconds()))), 10))
}

func rateLimitBucket(c *gin.Context) string {
	path := c.FullPath()
	if path == "" {
		path = c.Request.URL.Path
	}
	switch {
	case strings.HasPrefix(path, "/v1/files") && c.Request.Method == http.MethodPost:
		return "files_upload"
	case strings.HasPrefix(path, "/v1/files"):
		return "files_read"
	default:
		return "requests"
	}
}
