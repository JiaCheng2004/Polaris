package transport

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestRetryPolicyDefaults(t *testing.T) {
	var zero RetryPolicy
	if zero.attempts() != 1 || zero.initialDelay() != 200*time.Millisecond || zero.maxDelay() != defaultMaxBackoff {
		t.Fatalf("defaults = %d attempts, %v to %v", zero.attempts(), zero.initialDelay(), zero.maxDelay())
	}
	set := RetryPolicy{MaxAttempts: 4, InitialDelay: time.Second, MaxDelay: 2 * time.Second}
	if set.attempts() != 4 || set.initialDelay() != time.Second || set.maxDelay() != 2*time.Second {
		t.Fatalf("explicit policy not honored: %+v", set)
	}
}

func TestNextAttemptAfterResponse(t *testing.T) {
	const backoff = 10 * time.Millisecond
	policy := RetryPolicy{MaxAttempts: 2, InitialDelay: backoff, MaxDelay: time.Second}
	tests := []struct {
		name       string
		attempt    int
		status     int
		retryAfter string
		again      bool
		atLeast    time.Duration
	}{
		{name: "rate limit", attempt: 1, status: 429, again: true},
		{name: "server error", attempt: 1, status: 503, again: true},
		{name: "last attempt", attempt: 2, status: 503},
		{name: "caller fault", attempt: 1, status: 400},
		{name: "success", attempt: 1, status: 200},
		{name: "the provider names no time", attempt: 1, status: 429, retryAfter: "0", again: true},
		{name: "the provider names a time", attempt: 1, status: 429, retryAfter: "2", again: true, atLeast: 2 * time.Second},
		{name: "too long to wait", attempt: 1, status: 429, retryAfter: "3"},
		{name: "absurdly long", attempt: 1, status: 429, retryAfter: "9223372036854775807"},
		{name: "unreadable time", attempt: 1, status: 429, retryAfter: "soon", again: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			longest := time.Duration(0)
			for range 200 {
				resp := &http.Response{StatusCode: test.status, Header: http.Header{"Retry-After": {test.retryAfter}}}
				delay, again := policy.next(test.attempt, true, resp, nil)
				if again != test.again {
					t.Fatalf("again = %t, want %t", again, test.again)
				}
				if again && (delay < test.atLeast || delay > test.atLeast+backoff) {
					t.Fatalf("delay = %v, want %v plus at most %v", delay, test.atLeast, backoff)
				}
				longest = max(longest, delay)
			}
			// Callers that were refused together must not come back together.
			if test.again && longest == test.atLeast {
				t.Fatalf("every delay is %v", longest)
			}
		})
	}
}

func TestPausesGrowUpToTheLongestOne(t *testing.T) {
	const longest = time.Duration(1<<63 - 1)
	for _, test := range []struct {
		initial, limit time.Duration
		want           map[int]time.Duration
	}{
		{100, 1000, map[int]time.Duration{0: 100, 1: 100, 2: 200, 3: 400, 4: 800, 5: 1000, 6: 1000, 100: 1000}},
		{100, 400, map[int]time.Duration{2: 200, 3: 400, 4: 400}},
		{1, 1, map[int]time.Duration{1: 1, 2: 1}},
		{2000, 1000, map[int]time.Duration{1: 1000, 2: 1000}},
		// Extreme settings must not overflow.
		{longest, longest, map[int]time.Duration{1: longest, 2: longest}},
		{longest/2 + 1, longest, map[int]time.Duration{1: longest/2 + 1, 2: longest}},
	} {
		policy := RetryPolicy{InitialDelay: test.initial, MaxDelay: test.limit}
		for attempt, want := range test.want {
			if got := policy.longestDelay(attempt); got != want {
				t.Errorf("%d to %d, attempt %d: at most %d, want %d", test.initial, test.limit, attempt, got, want)
			}
			var drawn time.Duration
			for range 200 {
				pause := policy.backoff(attempt)
				if pause < 0 || pause >= want {
					t.Fatalf("%d to %d, attempt %d: a pause of %d", test.initial, test.limit, attempt, pause)
				}
				drawn = max(drawn, pause)
			}
			if drawn < want/2 {
				t.Errorf("%d to %d, attempt %d: 200 pauses are all below %d", test.initial, test.limit, attempt, want/2)
			}
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 7, 3, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{value: ""},
		{value: "5", want: 5 * time.Second, ok: true},
		{value: "0", ok: true},
		{value: "-3"},
		{value: "soon"},
		{value: "9223372036854775807", want: time.Duration(1<<63 - 1), ok: true},
		{value: now.Add(10 * time.Second).Format(http.TimeFormat), want: 10 * time.Second, ok: true},
		{value: now.Add(-time.Hour).Format(http.TimeFormat), ok: true},
	} {
		if got, ok := parseRetryAfter(test.value, now); got != test.want || ok != test.ok {
			t.Errorf("parseRetryAfter(%q) = %v, %t, want %v, %t", test.value, got, ok, test.want, test.ok)
		}
	}
}

func TestSleepWithContext(t *testing.T) {
	for _, delay := range []time.Duration{0, time.Millisecond} {
		if err := sleepWithContext(context.Background(), delay); err != nil {
			t.Fatalf("sleep of %v: %v", delay, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(2*time.Millisecond, cancel)
	for _, delay := range []time.Duration{time.Hour, 0} {
		if err := sleepWithContext(ctx, delay); !errors.Is(err, context.Canceled) {
			t.Fatalf("sleep of %v ended with %v, want a cancellation", delay, err)
		}
	}
}
