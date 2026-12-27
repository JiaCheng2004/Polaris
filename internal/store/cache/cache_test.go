package cache

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/servicetest"
)

func TestMemory(t *testing.T) {
	memory := NewMemory()
	defer func() { _ = memory.Close() }()
	testCache(t, memory)
}

func TestRedis(t *testing.T) {
	remote, err := NewRedis(servicetest.Address(t, servicetest.Valkey), TLSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = remote.Close() }()
	testCache(t, remote)

	t.Run("a damaged index", func(t *testing.T) {
		// The server does not undo what a failed script has done, so a value must not be
		// written before everything that can fail.
		namespace, key := uuid.New().String(), uuid.New().String()
		index, _ := redisBoundedMetadataKeys(namespace)
		if err := remote.Set(t.Context(), index, "not an index", time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := remote.SetBounded(t.Context(), namespace, key, "value", time.Minute, 1); err == nil {
			t.Fatal("SetBounded() did not notice the damage")
		}
		present(t, remote, map[string]bool{key: false})
	})
}

// testCache holds a cache against the description of the interface.
func testCache(t *testing.T, cache Cache) {
	unique := uuid.New().String() + ":"
	ctx := t.Context()
	bounded := func(t *testing.T, namespace, key, value string, limit int) {
		t.Helper()
		if err := cache.SetBounded(ctx, unique+namespace, unique+key, value, time.Minute, limit); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(keys map[string]bool) map[string]bool {
		with := map[string]bool{}
		for key, want := range keys {
			with[unique+key] = want
		}
		return with
	}

	t.Run("values", func(t *testing.T) {
		if err := cache.Ping(ctx); err != nil {
			t.Fatal(err)
		}
		key := unique + "value"
		present(t, cache, map[string]bool{key: false})
		for _, value := range []string{"first", "", "second\x00\xff"} {
			if err := cache.Set(ctx, key, value, 0); err != nil {
				t.Fatal(err)
			}
			if got, found, err := cache.Get(ctx, key); err != nil || !found || got != value {
				t.Fatalf("Get() = %q, %t, %v; want %q", got, found, err, value)
			}
		}
		if err := cache.Set(ctx, key, "short", 30*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Millisecond)
		present(t, cache, map[string]bool{key: false})
	})

	t.Run("counters", func(t *testing.T) {
		var calls sync.WaitGroup
		var counted atomic.Int64
		for range 60 {
			calls.Go(func() {
				count, added, err := cache.IncrementWithin(ctx, unique+"counter", 50, time.Minute)
				if err != nil || count < 1 || count > 50 {
					t.Errorf("IncrementWithin() = %d, %v", count, err)
				}
				if added {
					counted.Add(1)
				}
			})
		}
		calls.Wait()
		if counted.Load() != 50 {
			t.Errorf("%d of 60 simultaneous calls were counted, want 50", counted.Load())
		}
		count := func(limit int64, ttl time.Duration, want int64, wantAdded bool) {
			t.Helper()
			if got, added, err := cache.IncrementWithin(ctx, unique+"counter", limit, ttl); err != nil || got != want || added != wantAdded {
				t.Fatalf("IncrementWithin() = %d, %t, %v; want %d, %t", got, added, err, want, wantAdded)
			}
		}
		count(51, 200*time.Millisecond, 51, true)
		count(51, time.Hour, 51, false) // does not make it last longer
		count(-1, time.Hour, 51, false)
		time.Sleep(400 * time.Millisecond)
		count(0, time.Minute, 0, false)
		count(1, time.Minute, 1, true)
		if value, found, err := cache.Get(ctx, unique+"counter"); err != nil || !found || value != "1" {
			t.Errorf("Get() = %q, %t, %v", value, found, err)
		}
		if err := cache.Set(ctx, unique+"text", "text", time.Minute); err != nil {
			t.Fatal(err)
		}
		if _, _, err := cache.IncrementWithin(ctx, unique+"text", 5, time.Minute); err == nil {
			t.Error("a text was counted")
		}
	})

	t.Run("bounded", func(t *testing.T) {
		for _, key := range []string{"a", "b", "c"} {
			bounded(t, "one", key, "first", 2)
		}
		present(t, cache, keys(map[string]bool{"a": false, "b": true, "c": true}))
		bounded(t, "one", "b", "second", 2) // now c is the oldest
		bounded(t, "one", "d", "first", 2)
		present(t, cache, keys(map[string]bool{"b": true, "c": false, "d": true}))
		if value, _, err := cache.Get(ctx, unique+"b"); err != nil || value != "second" {
			t.Fatalf("Get() = %q, %v", value, err)
		}
		bounded(t, "two", "e", "first", 1)
		bounded(t, "two", "e", "second", 1) // makes room for nothing else than itself
		present(t, cache, keys(map[string]bool{"b": true, "d": true, "e": true}))
		bounded(t, "one", "f", "first", 1) // a smaller limit
		present(t, cache, keys(map[string]bool{"b": false, "d": false, "e": true, "f": true}))
	})

	t.Run("bounded at the same time", func(t *testing.T) {
		const writes, limit = 100, 9
		all := map[string]bool{}
		var calls sync.WaitGroup
		for i := range writes {
			key := fmt.Sprintf("same:%d", i)
			all[key] = true
			calls.Go(func() { bounded(t, "same", key, key, limit) })
		}
		calls.Wait()
		count := 0
		for key := range all {
			if _, found, err := cache.Get(ctx, unique+key); err != nil {
				t.Fatal(err)
			} else if found {
				count++
			}
		}
		if count != limit {
			t.Fatalf("%d entries remain, want %d", count, limit)
		}
	})

	t.Run("useless bounds", func(t *testing.T) {
		for name, err := range map[string]error{
			"no namespace": cache.SetBounded(ctx, "", unique, "value", time.Minute, 1),
			"no key":       cache.SetBounded(ctx, unique, "", "value", time.Minute, 1),
			"no room":      cache.SetBounded(ctx, unique, unique, "value", time.Minute, 0),
		} {
			if err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
	})
}

func present(t *testing.T, cache Cache, want map[string]bool) {
	t.Helper()
	for key, expected := range want {
		if _, found, err := cache.Get(t.Context(), key); err != nil || found != expected {
			t.Errorf("Get(%q) = %t, %v; want %t", key, found, err, expected)
		}
	}
}
