// Package drain lets a process stop without cutting off its realtime sessions.
// http.Server does not wait for them, because their connections are no longer its
// own.
package drain

import (
	"context"
	"sync"
	"sync/atomic"
)

// Registry counts the sessions of the process and tells them when to end.
type Registry struct {
	draining atomic.Bool
	once     sync.Once
	stop     chan struct{}

	mu       sync.Mutex
	sessions int
	left     chan struct{} // receives a value when a session has left
}

// NewRegistry returns a registry without sessions.
func NewRegistry() *Registry {
	return &Registry{stop: make(chan struct{}), left: make(chan struct{}, 1)}
}

// Join adds a session. It has to end once stop is closed, and to call leave when
// nothing of it is left to be done, such as recording what it cost.
func (r *Registry) Join() (stop <-chan struct{}, leave func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions++
	return r.stop, sync.OnceFunc(func() {
		r.mu.Lock()
		r.sessions--
		r.mu.Unlock()
		select {
		case r.left <- struct{}{}:
		default: // Drain has yet to notice that another session left.
		}
	})
}

// SetDraining makes the process report that it is not ready, so that load
// balancers send new sessions elsewhere. Running sessions go on.
func (r *Registry) SetDraining() { r.draining.Store(true) }

// Draining reports whether the process is about to stop.
func (r *Registry) Draining() bool { return r.draining.Load() }

// Sessions returns the number of sessions that have not left.
func (r *Registry) Sessions() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessions
}

// Drain tells every session to end, also those that join later, and waits until
// all have left or ctx ends.
func (r *Registry) Drain(ctx context.Context) {
	r.SetDraining()
	r.once.Do(func() { close(r.stop) })
	for r.Sessions() > 0 {
		select {
		case <-r.left:
		case <-ctx.Done():
			return
		}
	}
}
