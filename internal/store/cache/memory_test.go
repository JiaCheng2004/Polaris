package cache

import (
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// Expired entries go away although nobody asks for them, and with them their namespaces.
func TestMemorySweeps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		memory := NewMemory()
		fill := func(prefix string, count int, ttl time.Duration) {
			t.Helper()
			for index := range count {
				key := fmt.Sprintf("%s-%d", prefix, index)
				if err := memory.SetBounded(t.Context(), "namespace of "+prefix, key, "value", ttl, count); err != nil {
					t.Fatal(err)
				}
			}
		}
		fill("long", 700, time.Hour)
		fill("short", 300, time.Minute)
		time.Sleep(time.Minute)
		fill("more", 24, time.Hour)
		if len(memory.entries) != smallCrowd {
			t.Fatalf("%d entries before the cache is full", len(memory.entries))
		}
		fill("one", 1, time.Hour)
		if len(memory.entries) != 725 || len(memory.namespaces) != 3 || memory.crowd != 2*724 {
			t.Errorf("%d entries in %d namespaces remain, and the next look is at %d", len(memory.entries), len(memory.namespaces), memory.crowd)
		}
		present(t, memory, map[string]bool{"long-0": true, "more-0": true, "one-0": true, "short-0": false})
	})
}
