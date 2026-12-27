package multipartstream

import (
	"cmp"
	"context"
	"errors"
	"io"
	"sync"
)

// BoundedReader enforces an optional exact size and an absolute maximum while
// preserving source errors. It never returns a byte beyond either boundary.
type BoundedReader struct {
	ctx      context.Context
	source   io.Reader
	expected int64
	maxBytes int64

	mu    sync.Mutex
	count int64
	last  error // that the source returned together with its last bytes
	done  bool
	err   error // of a reader that is done, unless the body was complete
}

// NewBoundedReader wraps source. A positive expected value is enforced
// exactly. Non-positive expected values permit any non-empty body up to max.
func NewBoundedReader(ctx context.Context, source io.Reader, expected, maxBytes int64) *BoundedReader {
	if ctx == nil {
		ctx = context.Background()
	}
	return &BoundedReader{
		ctx:      ctx,
		source:   source,
		expected: expected,
		maxBytes: Limit(maxBytes),
	}
}

// Read implements io.Reader.
func (r *BoundedReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if r.done {
		return 0, cmp.Or(r.err, io.EOF)
	}
	if err := cmp.Or(r.last, r.ctx.Err()); err != nil {
		return 0, r.endLocked(err)
	}

	boundary := r.maxBytes
	if r.expected > 0 {
		boundary = min(boundary, r.expected)
	}
	if r.count == boundary {
		return 0, r.probeLocked()
	}
	n, err := r.source.Read(p[:min(int64(len(p)), boundary-r.count)])
	r.count += int64(n)
	if n > 0 {
		r.last = err
		return n, nil
	}
	if err != nil {
		return 0, r.endLocked(err)
	}
	return 0, nil
}

// Finalize verifies completion after an HTTP transport with a known
// Content-Length stops reading exactly at that length. It reads at most one
// probe byte and never consumes or exposes over-limit content.
func (r *BoundedReader) Finalize() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.done {
		if err := cmp.Or(r.last, r.ctx.Err()); err != nil {
			_ = r.endLocked(err)
		} else if r.expected > 0 && r.count == r.expected {
			_ = r.probeLocked()
		} else {
			_ = r.endLocked(&IncompleteError{})
		}
	}
	return normalizeError(r.err)
}

// TerminalError reports the source error observed while the HTTP transport
// consumed the body. It is useful for preferring an immutable-content failure
// over a generic net/http write error.
func (r *BoundedReader) TerminalError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err == nil && !errors.Is(r.last, io.EOF) {
		return normalizeError(r.last)
	}
	return normalizeError(r.err)
}

// probeLocked looks for a byte behind the last one that is allowed.
func (r *BoundedReader) probeLocked() error {
	var probe [1]byte
	n, err := r.source.Read(probe[:])
	switch {
	case n > 0 && r.expected > 0:
		return r.endLocked(&SizeError{Expected: r.expected, Actual: r.count + 1})
	case n > 0:
		return r.endLocked(&LimitError{MaxBytes: r.maxBytes})
	case err != nil:
		return r.endLocked(err)
	}
	return nil
}

// endLocked ends the reader because of an error, or because of io.EOF if the
// source has no more bytes. It returns io.EOF only for a complete body.
func (r *BoundedReader) endLocked(err error) error {
	if errors.Is(err, io.EOF) {
		err = nil
		if r.count == 0 || r.expected > 0 && r.count != r.expected {
			err = &SizeError{Expected: max(r.expected, 1), Actual: r.count}
		}
	}
	r.done, r.err = true, err
	return cmp.Or(err, io.EOF)
}
