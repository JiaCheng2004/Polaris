package cache

import (
	"container/list"
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// Memory is a cache for a single process.
type Memory struct {
	mu         sync.Mutex
	entries    map[string]*entry
	namespaces map[string]*list.List // of *entry, the oldest first
	crowd      int                   // the number of entries that makes it look for expired ones
}

const smallCrowd = 1024

type entry struct {
	key, value string
	expires    time.Time // zero if never
	namespace  string
	place      *list.Element // in its namespace, if it has one
}

func (e *entry) expired(now time.Time) bool {
	return !e.expires.IsZero() && !now.Before(e.expires)
}

func NewMemory() *Memory {
	return &Memory{entries: map[string]*entry{}, namespaces: map[string]*list.List{}, crowd: smallCrowd}
}

func (m *Memory) Get(_ context.Context, key string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if found := m.find(key); found != nil {
		return found.value, true, nil
	}
	return "", false, nil
}

func (m *Memory) Set(_ context.Context, key, value string, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.add(key, value, ttl)
	return nil
}

func (m *Memory) SetBounded(_ context.Context, namespace, key, value string, ttl time.Duration, maxEntries int) error {
	if err := checkBound(namespace, key, maxEntries); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	added := m.add(key, value, ttl)
	members := m.namespaces[namespace]
	if members == nil {
		members = list.New()
		m.namespaces[namespace] = members
	}
	added.namespace, added.place = namespace, members.PushBack(added)
	for members.Len() > maxEntries {
		m.remove(members.Front().Value.(*entry))
	}
	return nil
}

func (m *Memory) IncrementWithin(_ context.Context, key string, limit int64, ttl time.Duration) (int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	counter, count := m.find(key), int64(0)
	if counter != nil {
		var err error
		if count, err = strconv.ParseInt(counter.value, 10, 64); err != nil {
			return 0, false, fmt.Errorf("the value of %q is not a counter", key)
		}
	}
	if count >= limit {
		return count, false, nil
	}
	if counter == nil {
		counter = m.add(key, "", ttl)
	}
	count++
	counter.value, counter.expires = strconv.FormatInt(count, 10), expiry(ttl)
	return count, true, nil
}

func (m *Memory) Ping(context.Context) error { return nil }

func (m *Memory) Close() error { return nil }

func (m *Memory) find(key string) *entry {
	found := m.entries[key]
	if found != nil && found.expired(time.Now()) {
		m.remove(found)
		return nil
	}
	return found
}

func (m *Memory) add(key, value string, ttl time.Duration) *entry {
	if earlier := m.entries[key]; earlier != nil {
		m.remove(earlier)
	}
	// Nobody asks again for most keys, such as those of the rate limiter, which contain
	// the time, so reading alone would not remove them. Looking for them whenever the
	// cache has doubled costs little for each entry.
	if len(m.entries) >= m.crowd {
		m.sweep(time.Now())
		m.crowd = max(smallCrowd, 2*len(m.entries))
	}
	added := &entry{key: key, value: value, expires: expiry(ttl)}
	m.entries[key] = added
	return added
}

func (m *Memory) remove(e *entry) {
	delete(m.entries, e.key)
	if e.place == nil {
		return
	}
	members := m.namespaces[e.namespace]
	members.Remove(e.place)
	if members.Len() == 0 {
		delete(m.namespaces, e.namespace)
	}
}

func (m *Memory) sweep(now time.Time) {
	for _, e := range m.entries {
		if e.expired(now) {
			m.remove(e)
		}
	}
}

func expiry(ttl time.Duration) time.Time {
	if ttl <= 0 {
		return time.Time{}
	}
	return time.Now().Add(ttl)
}
