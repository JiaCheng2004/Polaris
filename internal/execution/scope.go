// Package execution carries the bounded lifetime and outbound-attempt state
// for one inbound gateway request. The scope is stored in context so retries,
// fallback candidates, hedges, redirects, and provider-specific transports all
// consume one concurrency-safe budget without depending on gateway packages.
package execution

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

var (
	// ErrAttemptBudgetExhausted means the request has already started the
	// maximum permitted number of outbound network attempts.
	ErrAttemptBudgetExhausted = errors.New("provider attempt budget exhausted")
	// ErrStreamIdleTimeout means an upstream upload or response body made no
	// transfer progress before the configured idle deadline.
	ErrStreamIdleTimeout = errors.New("provider transfer idle timeout")
	// ErrProviderAdmissionRejected means a provider circuit or concurrency gate
	// rejected work before network dispatch.
	ErrProviderAdmissionRejected = errors.New("provider admission rejected")
)

type scopeKey struct{}
type allowanceKey struct{}

// Scope is shared by every child context derived from one inbound request.
// Attempts is atomic because hedges consume the same scope concurrently.
type Scope struct {
	maxAttempts int64
	attempts    atomic.Int64
	idleTimeout time.Duration
	deadline    time.Time
}

type allowance struct {
	mu        sync.Mutex
	remaining int64
	scope     *Scope
	released  bool
}

// WithScope attaches one request execution scope and applies its absolute
// lifetime. A non-positive setting is deliberately rejected by configuration;
// the defensive fallbacks here keep direct tests and embedders bounded.
func WithScope(parent context.Context, maxAttempts int, deadline, idleTimeout time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if deadline <= 0 {
		deadline = 15 * time.Minute
	}
	if idleTimeout <= 0 {
		idleTimeout = 90 * time.Second
	}
	deadlineAt := time.Now().Add(deadline)
	if parentDeadline, ok := parent.Deadline(); ok && parentDeadline.Before(deadlineAt) {
		deadlineAt = parentDeadline
	}
	s := &Scope{maxAttempts: int64(maxAttempts), idleTimeout: idleTimeout, deadline: deadlineAt}
	ctx, cancel := context.WithDeadline(parent, deadlineAt)
	return context.WithValue(ctx, scopeKey{}, s), cancel
}

// WithChildScope creates a fresh attempt counter while preserving the parent
// execution policy and immutable absolute deadline. Realtime cascade turns use
// it so one long-lived session cannot either amplify without bounds or exhaust
// every later turn with the first turn's STT/chat/TTS calls.
func WithChildScope(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		return context.Background(), func() {}
	}
	s, ok := parent.Value(scopeKey{}).(*Scope)
	if !ok || s == nil {
		return parent, func() {}
	}
	child := &Scope{maxAttempts: s.maxAttempts, idleTimeout: s.idleTimeout, deadline: s.deadline}
	ctx, cancel := context.WithDeadline(parent, s.deadline)
	return context.WithValue(ctx, scopeKey{}, child), cancel
}

// AcquireOutboundAttempt atomically reserves one actual network attempt. A
// context without a scope is intentionally unbounded so provider adapters stay
// independently testable and usable by focused internal tools.
func AcquireOutboundAttempt(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s, ok := ctx.Value(scopeKey{}).(*Scope)
	if !ok || s == nil {
		return nil
	}
	// context.WithoutCancel deliberately preserves values. Retaining the
	// deadline in the scope prevents cleanup or recovery paths from using it to
	// escape the request's absolute outbound-execution boundary.
	if !s.deadline.IsZero() && !time.Now().Before(s.deadline) {
		return context.DeadlineExceeded
	}
	if credit, ok := ctx.Value(allowanceKey{}).(*allowance); ok && credit != nil {
		credit.mu.Lock()
		if !credit.released && credit.scope == s && credit.remaining > 0 {
			credit.remaining--
			credit.mu.Unlock()
			return nil
		}
		credit.mu.Unlock()
	}
	return s.acquire(1)
}

func (s *Scope) acquire(count int64) error {
	for {
		used := s.attempts.Load()
		if count < 1 || used > s.maxAttempts-count {
			return ErrAttemptBudgetExhausted
		}
		if s.attempts.CompareAndSwap(used, used+count) {
			return nil
		}
	}
}

// ReserveOutboundAttempts atomically preflights a known multi-call operation.
// Its returned context spends the reserved credits before requesting any extra
// attempts. Releasing returns unused credits, so failed validation or a shorter
// provider response cannot starve later fallback work.
func ReserveOutboundAttempts(ctx context.Context, count int) (context.Context, func(), error) {
	if count < 1 {
		return ctx, func() {}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ctx, func() {}, err
	}
	s, ok := ctx.Value(scopeKey{}).(*Scope)
	if !ok || s == nil {
		return ctx, func() {}, nil
	}
	if !s.deadline.IsZero() && !time.Now().Before(s.deadline) {
		return ctx, func() {}, context.DeadlineExceeded
	}
	// Nested provider helpers may preflight a subset of a reservation already
	// made by the gateway (for example, Google's two-step upload inside a
	// chat+files reservation). Reuse and, if necessary, atomically top up that
	// allowance instead of double-reserving the same physical calls.
	if existing, ok := ctx.Value(allowanceKey{}).(*allowance); ok && existing != nil && existing.scope == s {
		existing.mu.Lock()
		if !existing.released {
			needed := int64(count) - existing.remaining
			if needed > 0 {
				if err := s.acquire(needed); err != nil {
					existing.mu.Unlock()
					return ctx, func() {}, err
				}
				existing.remaining += needed
			}
			existing.mu.Unlock()
			return ctx, func() {}, nil
		}
		existing.mu.Unlock()
	}
	if err := s.acquire(int64(count)); err != nil {
		return ctx, func() {}, err
	}
	credit := &allowance{scope: s, remaining: int64(count)}
	release := func() {
		credit.mu.Lock()
		if credit.released {
			credit.mu.Unlock()
			return
		}
		credit.released = true
		unused := credit.remaining
		credit.remaining = 0
		credit.mu.Unlock()
		if unused > 0 {
			s.attempts.Add(-unused)
		}
	}
	return context.WithValue(ctx, allowanceKey{}, credit), release, nil
}

// Attempts reports the number of successful attempt reservations. It is
// intended for tests and low-cardinality diagnostics.
func Attempts(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	s, ok := ctx.Value(scopeKey{}).(*Scope)
	if !ok || s == nil {
		return 0
	}
	used := min(s.attempts.Load(), s.maxAttempts)
	return int(used)
}

// StreamIdleTimeout returns the configured no-progress timeout, or zero when
// the context is not attached to a gateway execution scope.
func StreamIdleTimeout(ctx context.Context) time.Duration {
	if ctx == nil {
		return 0
	}
	s, ok := ctx.Value(scopeKey{}).(*Scope)
	if !ok || s == nil {
		return 0
	}
	return s.idleTimeout
}

// ScopeExpired reports whether the immutable gateway execution deadline has
// elapsed. Transport health attribution uses it to distinguish a shared/caller
// deadline from a provider's own response-header timeout.
func ScopeExpired(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	s, ok := ctx.Value(scopeKey{}).(*Scope)
	return ok && s != nil && !s.deadline.IsZero() && !time.Now().Before(s.deadline)
}

// BoundContext reapplies the scope's absolute deadline when a caller used
// context.WithoutCancel for bounded cleanup. The returned cancel function must
// be called after the outbound response body closes.
func BoundContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.Background(), func() {}
	}
	s, ok := ctx.Value(scopeKey{}).(*Scope)
	if !ok || s == nil || s.deadline.IsZero() {
		return ctx, func() {}
	}
	if deadline, exists := ctx.Deadline(); exists && !deadline.After(s.deadline) {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, s.deadline)
}
