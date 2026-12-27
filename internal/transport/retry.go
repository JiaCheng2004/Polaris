package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

const defaultMaxBackoff = 5 * time.Second

// RetryPolicy governs how often one request is repeated against the same
// provider. The zero value means one attempt.
type RetryPolicy struct {
	MaxAttempts  int
	InitialDelay time.Duration
	MaxDelay     time.Duration
}

func (p RetryPolicy) attempts() int {
	if p.MaxAttempts < 1 {
		return 1
	}
	return p.MaxAttempts
}

func (p RetryPolicy) initialDelay() time.Duration {
	if p.InitialDelay <= 0 {
		return 200 * time.Millisecond
	}
	return p.InitialDelay
}

func (p RetryPolicy) maxDelay() time.Duration {
	if p.MaxDelay <= 0 {
		return defaultMaxBackoff
	}
	return p.MaxDelay
}

// backoff returns a random pause after the attempt with this number, which counts
// from one. The jitter keeps callers apart that failed together, so that they do
// not overload a provider together that is recovering.
func (p RetryPolicy) backoff(attempt int) time.Duration {
	return rand.N(p.longestDelay(attempt)) //nolint:gosec // a waiting time is no secret
}

// longestDelay doubles with every attempt, up to the maximum delay.
func (p RetryPolicy) longestDelay(attempt int) time.Duration {
	longest, limit := p.initialDelay(), p.maxDelay()
	for range attempt - 1 {
		if longest > limit/2 {
			return limit
		}
		longest *= 2
	}
	return min(longest, limit)
}

// next decides whether to repeat an attempt that ended with resp or err, and how
// long to wait before.
func (p RetryPolicy) next(attempt int, idempotent bool, resp *http.Response, err error) (delay time.Duration, again bool) {
	if attempt >= p.attempts() {
		return 0, false
	}
	delay = p.backoff(attempt)
	if err != nil {
		return delay, repeatable(err, idempotent)
	}
	if !retryableStatus(resp.StatusCode) {
		return 0, false
	}
	// The backoff also spreads the callers that were given the same time. When
	// the provider asks for more than this request can wait, repeating it sooner
	// would only be refused again.
	hint, _ := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	return min(hint, 2*p.maxDelay()) + delay, hint <= 2*p.maxDelay()
}

func retryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

// repeatable reports whether sending a request again after err is safe and can
// help. A generation whose connection broke may have run and been billed, so it
// is repeated only if it was never sent.
func repeatable(err error, idempotent bool) bool {
	var (
		certificate *tls.CertificateVerificationError
		notTLS      tls.RecordHeaderError
	)
	if isNotDispatched(err) || IsUnsafeURL(err) || errors.As(err, &certificate) || errors.As(err, &notTLS) {
		return false
	}
	return idempotent || isUnreachable(err)
}

// backoffSleep is the sleep used between retry attempts; it is a package var so
// tests can deterministically simulate an interrupted backoff.
var backoffSleep = sleepWithContext

func sleepWithContext(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// parseRetryAfter parses an HTTP Retry-After header value, supporting both the
// delta-seconds and HTTP-date forms. It returns the delay and whether a value
// was present and valid.
func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 {
			return 0, false
		}
		const maxSeconds = (1<<63 - 1) / int64(time.Second)
		if seconds > maxSeconds {
			return time.Duration(1<<63 - 1), true
		}
		return time.Duration(seconds) * time.Second, true
	}
	if t, err := http.ParseTime(value); err == nil {
		return max(t.Sub(now), 0), true
	}
	return 0, false
}
