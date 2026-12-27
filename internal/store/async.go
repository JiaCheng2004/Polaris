package store

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// ErrRowRejected marks a batch that the database refused because of the values
// in it. Writing the same rows again cannot succeed.
var ErrRowRejected = errors.New("telemetry row rejected")

const (
	maxTelemetryBatch    = 100
	telemetryWriteLimit  = 10 * time.Second
	telemetryCloseLimit  = 15 * time.Second
	telemetryAttempts    = 3
	telemetryRetryPause  = 50 * time.Millisecond
	defaultLogBuffer     = 1000
	defaultFlushInterval = 5 * time.Second
)

// UsageDropSink counts the rows that could not be stored.
type UsageDropSink interface {
	IncUsageDropped(kind, reason string)
}

// RequestLogBatchWriter stores request logs. Rows whose ID is already stored are
// skipped, so a batch can be written again after an unknown commit result.
type RequestLogBatchWriter interface {
	LogRequestBatch(context.Context, []RequestLog) error
}

// AuditEventBatchWriter stores audit events with the guarantees of
// RequestLogBatchWriter.
type AuditEventBatchWriter interface {
	LogAuditEventBatch(context.Context, []AuditEvent) error
}

type telemetryRow interface {
	requestID() string
}

// AsyncLogger writes telemetry rows in batches from its own goroutine, so a slow
// database does not slow down requests. Rows that cannot be stored are logged
// and counted. The methods accept a nil logger.
type AsyncLogger[T telemetryRow] struct {
	kind      string
	prepare   func(*T)
	write     func(context.Context, []T) error
	logger    *slog.Logger
	metrics   atomic.Pointer[UsageDropSink]
	entries   chan T
	interval  time.Duration
	batchSize int
	stop      chan struct{}
	done      chan struct{}

	// All writes end when Close gives up.
	writes context.Context
	giveUp context.CancelFunc

	mu     sync.RWMutex
	closed bool
}

type (
	// AsyncRequestLogger stores usage rows.
	AsyncRequestLogger = AsyncLogger[RequestLog]
	// AsyncAuditLogger stores audit events.
	AsyncAuditLogger = AsyncLogger[AuditEvent]
)

// NewAsyncRequestLogger starts a logger that runs until Close.
func NewAsyncRequestLogger(store RequestLogBatchWriter, logger *slog.Logger, cfg LoggerConfig) *AsyncRequestLogger {
	return newAsyncLogger("request", PrepareRequestLog, store.LogRequestBatch, logger, cfg)
}

// NewAsyncAuditLogger starts a logger that runs until Close. It returns nil
// without a store.
func NewAsyncAuditLogger(store AuditEventBatchWriter, logger *slog.Logger, cfg LoggerConfig) *AsyncAuditLogger {
	if store == nil {
		return nil
	}
	return newAsyncLogger("audit", PrepareAuditEvent, store.LogAuditEventBatch, logger, cfg)
}

func newAsyncLogger[T telemetryRow](kind string, prepare func(*T), write func(context.Context, []T) error, logger *slog.Logger, cfg LoggerConfig) *AsyncLogger[T] {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.BufferSize <= 0 {
		cfg.BufferSize = defaultLogBuffer
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = defaultFlushInterval
	}
	writes, giveUp := context.WithCancel(context.Background())
	l := &AsyncLogger[T]{
		kind:      kind,
		prepare:   prepare,
		write:     write,
		logger:    logger,
		entries:   make(chan T, cfg.BufferSize),
		interval:  cfg.FlushInterval,
		batchSize: min(cfg.BufferSize, maxTelemetryBatch),
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
		writes:    writes,
		giveUp:    giveUp,
	}
	go func() {
		defer giveUp()
		l.run()
	}()
	return l
}

// SetMetrics attaches the counter for dropped rows.
func (l *AsyncLogger[T]) SetMetrics(sink UsageDropSink) {
	if l != nil && sink != nil {
		l.metrics.Store(&sink)
	}
}

// Log queues the row and reports whether it was accepted. It never blocks.
func (l *AsyncLogger[T]) Log(entry T) bool {
	if l == nil {
		return false
	}
	l.prepare(&entry)
	refusal := l.enqueue(entry)
	if refusal == "" {
		return true
	}
	if refusal == "buffer_full" {
		l.logger.Warn("telemetry row dropped because the buffer is full", "kind", l.kind, "request_id", entry.requestID())
	}
	l.countDropped(refusal, 1)
	return false
}

// Keep is Log for a row that must not get lost: if the queue does not accept it, the
// request waits until it is stored, even if its caller has gone.
func (l *AsyncLogger[T]) Keep(ctx context.Context, entry T) {
	if l == nil {
		return
	}
	l.prepare(&entry)
	if l.enqueue(entry) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), telemetryWriteLimit)
	defer cancel()
	if err := l.write(ctx, []T{entry}); err != nil {
		l.logger.ErrorContext(ctx, "telemetry row dropped", "kind", l.kind, "request_id", entry.requestID(), "error", err)
		l.countDropped("write_failed", 1)
	}
}

// enqueue returns why the queue does not accept the row, or nothing if it does.
func (l *AsyncLogger[T]) enqueue(entry T) (refusal string) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.closed {
		return "closed"
	}
	select {
	case l.entries <- entry:
		return ""
	default:
		return "buffer_full"
	}
}

// Close stops accepting rows and writes the queued ones. It gives up when ctx
// ends or the database does not answer in time.
func (l *AsyncLogger[T]) Close(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	if !l.closed {
		l.closed = true
		close(l.stop)
		context.AfterFunc(ctx, l.giveUp)
		time.AfterFunc(telemetryCloseLimit, l.giveUp)
	}
	l.mu.Unlock()
	select {
	case <-l.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *AsyncLogger[T]) run() {
	defer close(l.done)
	ticker := time.NewTicker(l.interval)
	defer ticker.Stop()
	batch := make([]T, 0, l.batchSize)
	for {
		select {
		case entry := <-l.entries:
			if batch = append(batch, entry); len(batch) < l.batchSize {
				continue
			}
		case <-ticker.C:
		case <-l.stop:
			l.drain(batch)
			return
		}
		l.store(batch)
		batch = batch[:0]
	}
}

// drain writes the rows that Log accepted before Close.
func (l *AsyncLogger[T]) drain(batch []T) {
	for {
		select {
		case entry := <-l.entries:
			if batch = append(batch, entry); len(batch) < l.batchSize {
				continue
			}
			l.store(batch)
			batch = batch[:0]
		default:
			l.store(batch)
			return
		}
	}
}

// store writes the rows. When the database refuses a batch because of its
// content, the batch is halved until only the refused rows are lost.
func (l *AsyncLogger[T]) store(rows []T) {
	if len(rows) == 0 {
		return
	}
	err := l.writeWithRetry(rows)
	if err == nil {
		return
	}
	if errors.Is(err, ErrRowRejected) && len(rows) > 1 {
		half := len(rows) / 2
		l.store(rows[:half])
		l.store(rows[half:])
		return
	}
	l.logger.Error("telemetry rows dropped", "kind", l.kind, "rows", len(rows), "first_request_id", rows[0].requestID(), "error", err)
	l.countDropped("write_failed", len(rows))
}

func (l *AsyncLogger[T]) writeWithRetry(rows []T) error {
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(l.writes, telemetryWriteLimit)
		err := l.write(ctx, rows)
		cancel()
		if err == nil || errors.Is(err, ErrRowRejected) || attempt == telemetryAttempts {
			return err
		}
		l.logger.Warn("telemetry write failed, retrying", "kind", l.kind, "rows", len(rows), "attempt", attempt, "error", err)
		select {
		case <-time.After(telemetryRetryPause << (attempt - 1)):
		case <-l.writes.Done():
			return err
		}
	}
}

func (l *AsyncLogger[T]) countDropped(reason string, rows int) {
	sink := l.metrics.Load()
	if sink == nil {
		return
	}
	for range rows {
		(*sink).IncUsageDropped(l.kind, reason)
	}
}
