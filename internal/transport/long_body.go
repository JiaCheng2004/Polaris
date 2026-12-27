package transport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/execution"
)

type longBodyKey struct{}

func hasLongBody(ctx context.Context) bool {
	long, _ := ctx.Value(longBodyKey{}).(bool)
	return long
}

// DoLongBody sends a request whose upload or download may take longer than the
// timeout of client. The deadline of the gateway request still ends it, and so
// does a provider that stops making progress for the idle timeout. Callers
// outside a gateway request have to bound it through the context of req.
func DoLongBody(client *http.Client, req *http.Request) (*http.Response, error) {
	if client.Timeout > 0 {
		unlimited := *client
		unlimited.Timeout = 0
		client = &unlimited
	}
	ctx := context.WithValue(req.Context(), longBodyKey{}, true)
	idleTimeout := execution.StreamIdleTimeout(ctx)
	if req.Body == nil || req.Body == http.NoBody || idleTimeout <= 0 {
		return client.Do(req.WithContext(ctx)) //nolint:gosec // the caller has chosen the client for the address
	}

	ctx, cancel := context.WithCancelCause(ctx)
	watch := newUploadWatch(idleTimeout, func() { cancel(execution.ErrStreamIdleTimeout) })
	req = req.WithContext(ctx)
	req.Body = &watchedUpload{ReadCloser: req.Body, watch: watch}
	if getBody := req.GetBody; getBody != nil {
		req.GetBody = func() (io.ReadCloser, error) {
			body, err := getBody()
			if err != nil {
				return nil, err
			}
			return &watchedUpload{ReadCloser: body, watch: watch}, nil
		}
	}

	resp, err := client.Do(req) //nolint:gosec // the caller has chosen the client for the address
	watch.end()
	if errors.Is(context.Cause(ctx), execution.ErrStreamIdleTimeout) {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil, execution.ErrStreamIdleTimeout
	}
	if err != nil {
		cancel(nil)
		return nil, err
	}
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

// uploadWatch notices when the provider stops taking data. The time that the
// source of the upload needs does not count.
type uploadWatch struct {
	timeout time.Duration
	mu      sync.Mutex
	timer   *time.Timer
	ended   bool
}

func newUploadWatch(timeout time.Duration, expired func()) *uploadWatch {
	timer := time.AfterFunc(timeout, expired)
	timer.Stop()
	return &uploadWatch{timeout: timeout, timer: timer}
}

func (w *uploadWatch) start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	// The transport may go on reading after the provider has already answered.
	if !w.ended {
		w.timer.Reset(w.timeout)
	}
}

func (w *uploadWatch) pause() { w.timer.Stop() }

func (w *uploadWatch) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ended = true
	w.timer.Stop()
}

type watchedUpload struct {
	io.ReadCloser
	watch *uploadWatch
}

func (u *watchedUpload) Read(p []byte) (int, error) {
	u.watch.pause()
	n, err := u.ReadCloser.Read(p)
	if err == nil {
		u.watch.start()
	}
	return n, err
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelCauseFunc
}

func (b *cancelOnClose) Close() error {
	defer b.cancel(nil)
	return b.ReadCloser.Close()
}

// MarkProviderResponseFailure implements ResponseFailureMarker.
func (b *cancelOnClose) MarkProviderResponseFailure(err error) {
	MarkProviderResponseFailure(b.ReadCloser, err)
}
