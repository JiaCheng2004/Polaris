// Package cache keeps values for a limited time, in the process or in a Valkey server.
// Losing them must never matter for more than speed.
package cache

import (
	"context"
	"errors"
	"time"
)

// Cache is safe for concurrent use. A value without a positive ttl does not expire.
type Cache interface {
	// Get reports whether there is a value for key.
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	// SetBounded is Set for one of at most maxEntries keys of a namespace. The key that was
	// written the longest time ago makes room. A key must stay in one namespace.
	SetBounded(ctx context.Context, namespace, key, value string, ttl time.Duration, maxEntries int) error
	// IncrementWithin adds one to a counter that began with 0, unless it has reached the
	// limit. It returns the value of the counter, and whether this call has changed it. The
	// counter expires ttl after the last change.
	IncrementWithin(ctx context.Context, key string, limit int64, ttl time.Duration) (count int64, added bool, err error)
	Ping(ctx context.Context) error
	Close() error
}

func checkBound(namespace, key string, maxEntries int) error {
	if namespace == "" || key == "" || maxEntries <= 0 {
		return errors.New("a bounded cache needs a namespace, a key and a positive limit")
	}
	return nil
}
