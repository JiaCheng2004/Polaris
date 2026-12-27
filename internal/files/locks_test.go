package files

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
)

func TestLockTableLocksEachKeyOnItsOwn(t *testing.T) {
	table := newLockTable()
	counters := make([]int, 4) // The race detector reports a missing lock.
	var workers sync.WaitGroup
	for worker := range 200 {
		workers.Go(func() {
			key := worker % len(counters)
			release, err := table.acquire(t.Context(), strconv.Itoa(key))
			if err != nil {
				t.Error(err)
				return
			}
			counters[key]++
			release()
		})
	}
	workers.Wait()
	for key, count := range counters {
		if count != 50 {
			t.Errorf("counter %d = %d", key, count)
		}
	}
	if len(table.locks) != 0 {
		t.Errorf("%d locks are left", len(table.locks))
	}
}

func TestLockTableGivesUpWithTheContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		table := newLockTable()
		release, err := table.acquire(t.Context(), "key")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		given := make(chan error)
		go func() {
			_, err := table.acquire(ctx, "key")
			given <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-given; !errors.Is(err, context.Canceled) {
			t.Fatalf("acquire() error = %v", err)
		}
		release()
		if release, err = table.acquire(t.Context(), "key"); err != nil {
			t.Fatal(err)
		}
		release()
		if len(table.locks) != 0 {
			t.Fatalf("%d locks are left", len(table.locks))
		}
	})
}
