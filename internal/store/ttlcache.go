package store

import (
	"container/list"
	"sync"
	"time"
)

const ttlCacheEntries = 4096

// TTLCache keeps values in the process for a limited time. When it is full, it forgets
// the one that has not been used for the longest time.
type TTLCache[T any] struct {
	ttl   time.Duration
	limit int

	mu      sync.Mutex
	entries map[string]*list.Element // of used
	used    *list.List               // cachedValue[T], the last used one first
	clears  int
}

type cachedValue[T any] struct {
	key       string
	value     T
	expiresAt time.Time
}

// NewTTLCache returns a cache for 4096 values.
func NewTTLCache[T any](ttl time.Duration) *TTLCache[T] {
	return newTTLCache[T](ttl, ttlCacheEntries)
}

func newTTLCache[T any](ttl time.Duration, limit int) *TTLCache[T] {
	return &TTLCache[T]{ttl: ttl, limit: limit, entries: map[string]*list.Element{}, used: list.New()}
}

func (c *TTLCache[T]) Get(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.get(key)
}

func (c *TTLCache[T]) Set(key string, value T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set(key, value)
}

// Load returns the value from the cache or else from load. A value that was loaded while
// the cache was cleared can be out of date and is not kept.
func (c *TTLCache[T]) Load(key string, load func() (T, error)) (T, error) {
	c.mu.Lock()
	value, ok := c.get(key)
	clears := c.clears
	c.mu.Unlock()
	if ok {
		return value, nil
	}
	value, err := load()
	if err != nil {
		var none T
		return none, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clears == clears {
		c.set(key, value)
	}
	return value, nil
}

func (c *TTLCache[T]) Delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remove(c.entries[key])
}

func (c *TTLCache[T]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
	c.used.Init()
	c.clears++
}

func (c *TTLCache[T]) get(key string) (value T, ok bool) {
	element := c.entries[key]
	if element == nil {
		return value, false
	}
	entry := element.Value.(cachedValue[T])
	if !time.Now().Before(entry.expiresAt) {
		c.remove(element)
		return value, false
	}
	c.used.MoveToFront(element)
	return entry.value, true
}

func (c *TTLCache[T]) set(key string, value T) {
	c.remove(c.entries[key])
	c.entries[key] = c.used.PushFront(cachedValue[T]{key, value, time.Now().Add(c.ttl)})
	if len(c.entries) > c.limit {
		c.remove(c.used.Back())
	}
}

func (c *TTLCache[T]) remove(element *list.Element) {
	if element != nil {
		delete(c.entries, c.used.Remove(element).(cachedValue[T]).key)
	}
}
