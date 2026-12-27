package files

import (
	"context"
	"sync"
)

// lockTable is a mutex for each key. It holds only the keys in use.
type lockTable struct {
	mu    sync.Mutex
	locks map[string]*keyLock
}

type keyLock struct {
	held  chan struct{}
	users int
}

func newLockTable() *lockTable {
	return &lockTable{locks: make(map[string]*keyLock)}
}

// acquire waits for the lock of key until ctx ends. The returned function
// releases the lock.
func (t *lockTable) acquire(ctx context.Context, key string) (func(), error) {
	t.mu.Lock()
	lock := t.locks[key]
	if lock == nil {
		lock = &keyLock{held: make(chan struct{}, 1)}
		t.locks[key] = lock
	}
	lock.users++
	t.mu.Unlock()

	select {
	case lock.held <- struct{}{}:
		return func() {
			<-lock.held
			t.leave(key, lock)
		}, nil
	case <-ctx.Done():
		t.leave(key, lock)
		return nil, ctx.Err()
	}
}

func (t *lockTable) leave(key string, lock *keyLock) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if lock.users--; lock.users == 0 {
		delete(t.locks, key)
	}
}

var materializeLocks = newLockTable()
