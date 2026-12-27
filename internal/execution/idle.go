package execution

import (
	"context"
	"io"
	"sync"
	"time"
)

// WrapResponseBody limits how long one Read of body may wait for data. The time
// between reads does not count: a slow consumer is not the provider's fault, and
// the deadline of the request bounds it.
func WrapResponseBody(ctx context.Context, body io.ReadCloser) io.ReadCloser {
	timeout := StreamIdleTimeout(ctx)
	if body == nil || timeout <= 0 {
		return body
	}
	idle := &idleBody{body: body, timeout: timeout}
	idle.timer = time.AfterFunc(timeout, idle.expire)
	idle.timer.Stop()
	return idle
}

type idleBody struct {
	body    io.ReadCloser
	timeout time.Duration
	timer   *time.Timer

	mu      sync.Mutex
	expired bool
	closing sync.Once
	err     error
}

func (b *idleBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.timeout)
	n, err := b.body.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.expired {
			// Closing the body made its pending Read fail with an error that
			// depends on the transport.
			return n, ErrStreamIdleTimeout
		}
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.timer.Stop()
	b.closing.Do(func() { b.err = b.body.Close() })
	return b.err
}

func (b *idleBody) expire() {
	b.mu.Lock()
	b.expired = true
	b.mu.Unlock()
	b.closing.Do(func() { b.err = b.body.Close() })
}
