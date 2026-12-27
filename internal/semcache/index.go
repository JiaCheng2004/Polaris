package semcache

import (
	"crypto/sha256"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// maxEntries bounds the questions of all scopes together, unless more are
	// configured for one. With vectors of 1536 dimensions they take about 30 MiB.
	maxEntries = 5000
	// sweepInterval is the time between two searches for expired questions.
	sweepInterval = time.Minute
	// rounding is what the similarity of a text to itself can lack to 1.
	rounding = 1e-6
)

// entry is a question whose answer is stored.
type entry struct {
	question [sha256.Size]byte
	vector   []float32 // of length 1
	answer   string    // its key in the AnswerStore
	expires  time.Time
	used     atomic.Uint64 // the larger, the more recent
}

// index holds the questions. A lookup compares with every question of its scope,
// which is fast enough for the few thousand that the bounds allow.
type index struct {
	mu     sync.RWMutex
	scopes map[Scope][]*entry // never empty lists
	uses   atomic.Uint64
	swept  time.Time
}

// best returns the answer to the most similar question, if its similarity is at
// least threshold.
func (x *index) best(scope Scope, question [sha256.Size]byte, vector []float32, threshold float64, now time.Time) (answer string, score float64) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var found *entry
	for _, e := range x.scopes[scope] {
		if e.question != question || !now.Before(e.expires) || len(e.vector) != len(vector) {
			continue
		}
		if s := float64(dot(e.vector, vector)); s >= threshold-rounding && (found == nil || s > score) {
			found, score = e, s
		}
	}
	if found == nil {
		return "", 0
	}
	found.used.Store(x.uses.Add(1))
	return found.answer, min(score, 1)
}

// add stores a question, or replaces the one with the same answer. If there are
// more than limit in the scope or more than total in all, the least recently used
// ones go.
func (x *index) add(scope Scope, e *entry, limit, total int, now time.Time) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if now.Sub(x.swept) >= sweepInterval {
		x.removeWhere(func(_ Scope, old *entry) bool { return !now.Before(old.expires) })
		x.swept = now
	}
	if x.scopes == nil {
		x.scopes = map[Scope][]*entry{}
	}
	e.used.Store(x.uses.Add(1))
	entries := slices.DeleteFunc(x.scopes[scope], func(old *entry) bool { return old.answer == e.answer })
	entries = append(entries, e)
	for len(entries) > limit {
		oldest := leastUsed(entries)
		entries = slices.Delete(entries, oldest, oldest+1)
	}
	x.scopes[scope] = entries
	for x.size() > total {
		x.evict()
	}
}

func (x *index) remove(scope Scope, answer string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.removeWhere(func(s Scope, e *entry) bool { return s == scope && e.answer == answer })
}

func (x *index) purge(project, model string) int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.removeWhere(func(s Scope, _ *entry) bool {
		return (project == "" || s.Project == project) && (model == "" || s.Model == model)
	})
}

func (x *index) removeWhere(match func(Scope, *entry) bool) (removed int) {
	for scope, entries := range x.scopes {
		before := len(entries)
		entries = slices.DeleteFunc(entries, func(e *entry) bool { return match(scope, e) })
		removed += before - len(entries)
		if len(entries) == 0 {
			delete(x.scopes, scope)
		} else {
			x.scopes[scope] = entries
		}
	}
	return removed
}

func (x *index) size() int {
	total := 0
	for _, entries := range x.scopes {
		total += len(entries)
	}
	return total
}

// evict removes the least recently used question of all scopes.
func (x *index) evict() {
	var oldest *entry
	for _, entries := range x.scopes {
		if e := entries[leastUsed(entries)]; oldest == nil || e.used.Load() < oldest.used.Load() {
			oldest = e
		}
	}
	x.removeWhere(func(_ Scope, e *entry) bool { return e == oldest })
}

func leastUsed(entries []*entry) int {
	least := 0
	for i, e := range entries {
		if e.used.Load() < entries[least].used.Load() {
			least = i
		}
	}
	return least
}

// dot returns the dot product of two vectors of the same length. Four sums at a
// time are several times faster than one.
func dot(a, b []float32) float32 {
	var s0, s1, s2, s3 float32
	b = b[:len(a)]
	i := 0
	for ; i+4 <= len(a); i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	for ; i < len(a); i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}
