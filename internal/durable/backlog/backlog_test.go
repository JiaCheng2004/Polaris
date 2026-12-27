package backlog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestDrainRepeatsUntilTheBacklogIsGone(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ rows, batch, wantSteps int }{
		"empty":         {rows: 0, batch: 10, wantSteps: 1},
		"short batch":   {rows: 7, batch: 10, wantSteps: 1},
		"full batch":    {rows: 10, batch: 10, wantSteps: 2},
		"large backlog": {rows: 1_001, batch: 100, wantSteps: 11},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remaining, steps := test.rows, 0
			total, err := Drain(context.Background(), test.batch, func(_ context.Context, limit int) (int64, error) {
				steps++
				handled := min(limit, remaining)
				remaining -= handled
				return int64(handled), nil
			})
			if err != nil || total != int64(test.rows) || steps != test.wantSteps {
				t.Fatalf("Drain() = %d, %v after %d steps, want %d rows in %d steps", total, err, steps, test.rows, test.wantSteps)
			}
		})
	}
}

func TestDrainStopsOnErrorAndRejectsInvalidBatches(t *testing.T) {
	t.Parallel()
	broken := errors.New("broken")
	calls := 0
	total, err := Drain(context.Background(), 5, func(context.Context, int) (int64, error) {
		calls++
		if calls == 2 {
			return 2, broken
		}
		return 5, nil
	})
	if !errors.Is(err, broken) || total != 7 || calls != 2 {
		t.Fatalf("Drain() = %d, %v after %d calls", total, err, calls)
	}
	for _, batch := range []int{-1, 0, maxBatch + 1} {
		if _, err := Drain(context.Background(), batch, nil); err == nil {
			t.Fatalf("Drain(batch %d) accepted", batch)
		}
	}
}

func TestEachTriesABadRowOnceAndHandlesTheRest(t *testing.T) {
	t.Parallel()
	pending := make([]string, 25)
	for index := range pending {
		pending[index] = fmt.Sprintf("row-%02d", index)
	}
	attempts := map[string]int{}
	list := func(_ context.Context, skip []string, limit int) ([]string, error) {
		var ids []string
		for _, id := range pending {
			if !slices.Contains(skip, id) && len(ids) < limit {
				ids = append(ids, id)
			}
		}
		return ids, nil
	}
	handled, err := Each(context.Background(), 10, list, func(_ context.Context, id string) error {
		attempts[id]++
		if id == "row-00" {
			return errors.New("corrupt")
		}
		pending = slices.DeleteFunc(pending, func(candidate string) bool { return candidate == id })
		return nil
	})
	if handled != 24 || len(pending) != 1 || attempts["row-00"] != 1 {
		t.Fatalf("handled = %d, pending = %v, attempts for the bad row = %d", handled, pending, attempts["row-00"])
	}
	if err == nil || !strings.Contains(err.Error(), "row-00: corrupt") {
		t.Fatalf("Each() error = %v, want the id and cause of the bad row", err)
	}
}

func TestEachGivesUpWhenEveryRowFails(t *testing.T) {
	t.Parallel()
	ids := make([]string, 100)
	for index := range ids {
		ids[index] = fmt.Sprintf("row-%d", index)
	}
	calls := 0
	handled, err := Each(context.Background(), len(ids),
		func(context.Context, []string, int) ([]string, error) { return ids, nil },
		func(context.Context, string) error { calls++; return errors.New("database is down") },
	)
	if handled != 0 || calls != maxFailures || err == nil {
		t.Fatalf("Each() = %d, %v after %d calls, want to stop after %d", handled, err, calls, maxFailures)
	}
}

func TestEachStopsWhenCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	handled, err := Each(ctx, 10,
		func(context.Context, []string, int) ([]string, error) { return []string{"a", "b", "c"}, nil },
		func(context.Context, string) error { cancel(); return nil },
	)
	if handled != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("Each() = %d, %v, want one row and context.Canceled", handled, err)
	}
}
