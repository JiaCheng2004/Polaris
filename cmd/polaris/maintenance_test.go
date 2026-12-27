package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
)

func TestMaintenanceGoesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		runs := map[string]int{}
		var limit time.Duration
		count := func(name string, run func(context.Context) ([]any, error)) chore {
			return chore{name, func(ctx context.Context) ([]any, error) {
				runs[name]++
				return run(ctx)
			}}
		}
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			maintain(ctx, slog.New(slog.NewTextHandler(&log, nil)), time.Hour, []chore{
				count("panics", func(context.Context) ([]any, error) { panic("broken") }),
				count("fails", func(context.Context) ([]any, error) { return rows(3, errors.New("no connection")) }),
				count("hangs", func(ctx context.Context) ([]any, error) {
					start := time.Now()
					<-ctx.Done()
					limit = time.Since(start)
					return nil, ctx.Err()
				}),
				count("works", func(context.Context) ([]any, error) { return rows(int64(7), nil) }),
				count("idles", func(context.Context) ([]any, error) { return rows(0, nil) }),
			})
		}()
		time.Sleep(2*time.Hour + 30*time.Minute)
		cancel()
		<-ended
		for _, name := range []string{"panics", "fails", "hangs", "works", "idles"} {
			if runs[name] != 3 {
				t.Errorf("%q ran %d times, want 3", name, runs[name])
			}
		}
		if limit != choreTime {
			t.Errorf("a chore may take %v, want %v", limit, choreTime)
		}
		for text, want := range map[string]int{
			`msg="background task panicked" task=panics error=broken stack=`:        3,
			`msg="maintenance failed" task=fails error="no connection" rows=3`:      3,
			`msg="maintenance failed" task=hangs error="context deadline exceeded"`: 3,
			`msg=maintenance task=works rows=7`:                                     3,
			`idles`:                                                                 0,
		} {
			if got := strings.Count(log.String(), text); got != want {
				t.Errorf("%q is %d times in the log, want %d:\n%s", text, got, want, log.String())
			}
		}
	})
}

func TestMaintenanceEndsWithTheProcess(t *testing.T) {
	var log bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	later := false
	maintain(ctx, slog.New(slog.NewTextHandler(&log, nil)), time.Hour, []chore{
		{"interrupted", func(ctx context.Context) ([]any, error) {
			cancel()
			return nil, ctx.Err()
		}},
		{"later", func(context.Context) ([]any, error) {
			later = true
			return nil, nil
		}},
	})
	if later || log.Len() > 0 {
		t.Errorf("the next chore ran: %v, log: %s", later, log.String())
	}
}

type telemetry struct {
	remaining map[string]int64
	before    map[string][]time.Time
}

func (s *telemetry) purge(kind string, before time.Time, limit int) (int64, error) {
	deleted := min(s.remaining[kind], int64(limit))
	s.remaining[kind] -= deleted
	s.before[kind] = append(s.before[kind], before)
	return deleted, nil
}

func (s *telemetry) PurgeRequestLogs(_ context.Context, before time.Time, limit int) (int64, error) {
	return s.purge("usage", before, limit)
}

func (s *telemetry) PurgeAuditEvents(_ context.Context, before time.Time, limit int) (int64, error) {
	return s.purge("audit", before, limit)
}

func TestTelemetryIsDeletedAfterItsRetention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stored := &telemetry{
			remaining: map[string]int64{"usage": 2*purgeBatch + 5},
			before:    map[string][]time.Time{},
		}
		chores := telemetryChores(stored, config.StoreConfig{LogRetentionDays: 30, AuditRetentionDays: 365})
		for i, want := range []string{"rows 2005", ""} {
			done, err := chores[i].run(t.Context())
			if got := strings.TrimSpace(strings.Join(texts(done), " ")); got != want || err != nil {
				t.Errorf("%s: %q, %v, want %q", chores[i].name, got, err, want)
			}
		}
		for kind, want := range map[string]struct{ calls, days int }{"usage": {3, 30}, "audit": {1, 365}} {
			calls := stored.before[kind]
			if len(calls) != want.calls {
				t.Errorf("%s: %d batches, want %d", kind, len(calls), want.calls)
			}
			for _, before := range calls {
				if wanted := time.Now().UTC().AddDate(0, 0, -want.days); !before.Equal(wanted) || before.Location() != time.UTC {
					t.Errorf("%s: deleted everything before %v, want %v", kind, before, wanted)
				}
			}
		}
	})
}

func texts(values []any) []string {
	var result []string
	for _, value := range values {
		result = append(result, slog.AnyValue(value).String())
	}
	return result
}
