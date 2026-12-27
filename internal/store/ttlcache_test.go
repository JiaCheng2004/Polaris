package store

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func wantCached(t *testing.T, cache *TTLCache[int], want map[string]int, missing ...string) {
	t.Helper()
	for key, value := range want {
		if got, ok := cache.Get(key); !ok || got != value {
			t.Errorf("%s = %d, %t, want %d", key, got, ok, value)
		}
	}
	for _, key := range missing {
		if got, ok := cache.Get(key); ok {
			t.Errorf("%s = %d, want none", key, got)
		}
	}
	if len(cache.entries) != cache.used.Len() {
		t.Errorf("%d entries, but %d in their order", len(cache.entries), cache.used.Len())
	}
}

func TestTTLCacheForgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := NewTTLCache[int](time.Minute)
		cache.Set("one", 1)
		wantCached(t, cache, map[string]int{"one": 1}, "unknown")
		time.Sleep(time.Second)
		cache.Set("one", 11) // for a minute from now on
		time.Sleep(time.Minute - time.Nanosecond)
		wantCached(t, cache, map[string]int{"one": 11})
		time.Sleep(time.Nanosecond)
		wantCached(t, cache, nil, "one")

		cache.Set("two", 2)
		cache.Set("three", 3)
		cache.Delete("two")
		cache.Delete("unknown")
		wantCached(t, cache, map[string]int{"three": 3}, "two")
		cache.Clear()
		wantCached(t, cache, nil, "three")
	})
}

func TestTTLCacheIsLimited(t *testing.T) {
	cache := newTTLCache[int](time.Minute, 2)
	cache.Set("one", 1)
	cache.Set("two", 2)
	wantCached(t, cache, map[string]int{"one": 1})
	cache.Set("three", 3)
	wantCached(t, cache, map[string]int{"one": 1, "three": 3}, "two")
	cache.Set("one", 11)
	wantCached(t, cache, map[string]int{"one": 11, "three": 3})
}

func TestTTLCacheLoads(t *testing.T) {
	cache := NewTTLCache[int](time.Minute)
	loads := 0
	next := func() (int, error) { loads++; return loads, nil }
	for range 2 {
		if value, err := cache.Load("one", next); value != 1 || err != nil {
			t.Errorf("Load() = %d, %v, want 1", value, err)
		}
	}
	if value, err := cache.Load("broken", func() (int, error) { return 5, errors.New("down") }); value != 0 || err == nil {
		t.Errorf("Load() = %d, %v, want the error", value, err)
	}
	wantCached(t, cache, map[string]int{"one": 1}, "broken")

	// What is read before a change must not be kept after it.
	value, err := cache.Load("revoked", func() (int, error) { cache.Clear(); return 7, nil })
	if value != 7 || err != nil {
		t.Errorf("Load() = %d, %v, want 7", value, err)
	}
	wantCached(t, cache, nil, "revoked", "one")
}
