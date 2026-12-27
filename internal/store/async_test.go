package store

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

var errUnavailable = errors.New("database unavailable")

// recorder is a store that keeps every call. The answer decides about each one.
type recorder struct {
	mu     sync.Mutex
	calls  [][]RequestLog
	stored map[string]RequestLog
	answer func(ctx context.Context, call int, rows []RequestLog) error
}

func (r *recorder) LogRequestBatch(ctx context.Context, rows []RequestLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, slices.Clone(rows))
	if r.answer != nil {
		if err := r.answer(ctx, len(r.calls), rows); err != nil {
			return err
		}
	}
	if r.stored == nil {
		r.stored = map[string]RequestLog{}
	}
	for _, row := range rows {
		r.stored[row.ID] = row
	}
	return nil
}

func (r *recorder) callSizes() (sizes []int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, call := range r.calls {
		sizes = append(sizes, len(call))
	}
	return sizes
}

type dropCounter struct {
	mu   sync.Mutex
	rows map[string]int
}

func (d *dropCounter) IncUsageDropped(kind, reason string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rows == nil {
		d.rows = map[string]int{}
	}
	d.rows[kind+"/"+reason]++
}

func wantDropped(t *testing.T, dropped *dropCounter, want map[string]int) {
	t.Helper()
	dropped.mu.Lock()
	defer dropped.mu.Unlock()
	if !maps.Equal(dropped.rows, want) {
		t.Fatalf("dropped rows = %v, want %v", dropped.rows, want)
	}
}

func startLogger(writer RequestLogBatchWriter, bufferSize int) (*AsyncRequestLogger, *dropCounter) {
	logger := NewAsyncRequestLogger(writer, slog.New(slog.DiscardHandler), NewLoggerConfig(bufferSize, time.Minute))
	dropped := &dropCounter{}
	logger.SetMetrics(dropped)
	return logger, dropped
}

func logRows(t *testing.T, logger *AsyncRequestLogger, rows int) {
	t.Helper()
	for row := range rows {
		if !logger.Log(RequestLog{RequestID: strconv.Itoa(row)}) {
			t.Fatalf("row %d was not accepted", row)
		}
	}
}

func closeLogger(t *testing.T, logger *AsyncRequestLogger) {
	t.Helper()
	if err := logger.Close(t.Context()); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestAsyncLoggerWritesBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writer := &recorder{}
		logger, dropped := startLogger(writer, 1000)
		logRows(t, logger, 100)
		synctest.Wait()
		if sizes := writer.callSizes(); !slices.Equal(sizes, []int{100}) {
			t.Fatalf("a full batch was written as %v", sizes)
		}
		logRows(t, logger, 3)
		time.Sleep(time.Minute)
		synctest.Wait()
		if sizes := writer.callSizes(); !slices.Equal(sizes, []int{100, 3}) {
			t.Fatalf("writes after the interval = %v", sizes)
		}
		time.Sleep(time.Hour)
		closeLogger(t, logger)
		if sizes := writer.callSizes(); !slices.Equal(sizes, []int{100, 3}) {
			t.Fatalf("writes without new rows = %v", sizes)
		}
		wantDropped(t, dropped, nil)
	})
}

func TestAsyncLoggerWritesQueuedRowsOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		writer := &recorder{answer: func(_ context.Context, call int, _ []RequestLog) error {
			if call == 1 {
				close(started)
				<-release
			}
			return nil
		}}
		logger, dropped := startLogger(writer, 1000)
		logRows(t, logger, 100)
		<-started
		logRows(t, logger, 250)
		closed := make(chan error)
		go func() { closed <- logger.Close(context.Background()) }()
		synctest.Wait()
		if logger.Log(RequestLog{RequestID: "late"}) {
			t.Fatal("a row was accepted after Close")
		}
		close(release)
		if err := <-closed; err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		if sizes := writer.callSizes(); !slices.Equal(sizes, []int{100, 100, 100, 50}) || len(writer.stored) != 350 {
			t.Fatalf("writes = %v with %d rows", sizes, len(writer.stored))
		}
		closeLogger(t, logger)
		wantDropped(t, dropped, map[string]int{"request/closed": 1})
	})
}

// The database may have stored the rows although the answer is an error. The
// next attempt therefore has to carry the same IDs.
func TestAsyncLoggerRepeatsTheSameRows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writer := &recorder{answer: func(_ context.Context, call int, _ []RequestLog) error {
			if call < telemetryAttempts {
				return errUnavailable
			}
			return nil
		}}
		logger, dropped := startLogger(writer, 10)
		logRows(t, logger, 2)
		closeLogger(t, logger)
		if len(writer.calls) != telemetryAttempts || writer.calls[0][0].ID == "" {
			t.Fatalf("calls = %+v", writer.calls)
		}
		for _, call := range writer.calls {
			if !slices.Equal(call, writer.calls[0]) {
				t.Fatalf("attempts differ: %+v and %+v", call, writer.calls[0])
			}
		}
		wantDropped(t, dropped, nil)
	})
}

func TestAsyncLoggerCountsRowsThatItGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writer := &recorder{answer: func(context.Context, int, []RequestLog) error { return errUnavailable }}
		logger, dropped := startLogger(writer, 10)
		logRows(t, logger, 4)
		closeLogger(t, logger)
		if sizes := writer.callSizes(); !slices.Equal(sizes, []int{4, 4, 4}) {
			t.Fatalf("writes = %v", sizes)
		}
		wantDropped(t, dropped, map[string]int{"request/write_failed": 4})
	})
}

func TestAsyncLoggerLosesOnlyRefusedRows(t *testing.T) {
	for _, refused := range [][]string{{"0"}, {"17", "18", "99"}, {"50"}} {
		t.Run(strings.Join(refused, ","), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				writer := &recorder{answer: func(_ context.Context, _ int, rows []RequestLog) error {
					for _, row := range rows {
						if slices.Contains(refused, row.RequestID) {
							return fmt.Errorf("insert: %w", ErrRowRejected)
						}
					}
					return nil
				}}
				logger, dropped := startLogger(writer, 1000)
				logRows(t, logger, 100)
				closeLogger(t, logger)
				if len(writer.stored) != 100-len(refused) {
					t.Fatalf("stored %d rows of 100, %d were refused", len(writer.stored), len(refused))
				}
				// Halving 100 rows takes at most seven steps for each refused row.
				if limit := 1 + 14*len(refused); len(writer.calls) > limit {
					t.Fatalf("%d writes, want at most %d", len(writer.calls), limit)
				}
				wantDropped(t, dropped, map[string]int{"request/write_failed": len(refused)})
			})
		})
	}
}

func TestAsyncLoggerDropsRowsWhenTheBufferIsFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		writer := &recorder{answer: func(context.Context, int, []RequestLog) error { <-release; return nil }}
		logger, dropped := startLogger(writer, 1)
		logRows(t, logger, 1)
		synctest.Wait()
		logRows(t, logger, 1)
		if logger.Log(RequestLog{}) {
			t.Fatal("a row was accepted into a full buffer")
		}
		close(release)
		closeLogger(t, logger)
		wantDropped(t, dropped, map[string]int{"request/buffer_full": 1})
	})
}

func TestAsyncLoggerCloseDoesNotWaitForADeadDatabase(t *testing.T) {
	hang := func(ctx context.Context, _ int, _ []RequestLog) error {
		<-ctx.Done()
		return ctx.Err()
	}
	synctest.Test(t, func(t *testing.T) {
		logger, dropped := startLogger(&recorder{answer: hang}, 1000)
		// The first batch is being written when Close is called.
		logRows(t, logger, 100)
		synctest.Wait()
		logRows(t, logger, 250)
		began := time.Now()
		if err := logger.Close(context.Background()); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		if waited := time.Since(began); waited > telemetryCloseLimit {
			t.Fatalf("Close() took %v", waited)
		}
		wantDropped(t, dropped, map[string]int{"request/write_failed": 350})
	})
	synctest.Test(t, func(t *testing.T) {
		logger, _ := startLogger(&recorder{answer: hang}, 1000)
		logRows(t, logger, 1)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := logger.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Close() error = %v, want the end of the context", err)
		}
		synctest.Wait()
	})
}

type auditRecorder struct {
	events []AuditEvent
	err    error
}

func (r *auditRecorder) LogAuditEventBatch(ctx context.Context, events []AuditEvent) error {
	if err := cmp.Or(r.err, ctx.Err()); err != nil {
		return err
	}
	r.events = append(r.events, events...)
	return nil
}

func TestAsyncAuditLogger(t *testing.T) {
	writer := &auditRecorder{}
	var output bytes.Buffer
	logger := NewAsyncAuditLogger(writer, slog.New(slog.NewTextHandler(&output, nil)), LoggerConfig{})
	dropped := &dropCounter{}
	logger.SetMetrics(dropped)
	if !logger.Log(AuditEvent{Kind: "file.created", ResourceID: "a"}) {
		t.Fatal("the event was not accepted")
	}
	if err := logger.Close(t.Context()); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if len(writer.events) != 1 || writer.events[0].ID == "" || writer.events[0].MetadataJSON != "{}" {
		t.Fatalf("events = %+v", writer.events)
	}
	logger.Log(AuditEvent{})
	wantDropped(t, dropped, map[string]int{"audit/closed": 1})
	if output.Len() != 0 {
		t.Fatalf("log output = %s", output.String())
	}
}

func TestAsyncLoggerKeep(t *testing.T) {
	writer := &auditRecorder{}
	logger := NewAsyncAuditLogger(writer, slog.New(slog.DiscardHandler), LoggerConfig{FlushInterval: time.Hour})
	dropped := &dropCounter{}
	logger.SetMetrics(dropped)
	logger.Keep(t.Context(), AuditEvent{Kind: "queued"})
	if err := logger.Close(t.Context()); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	logger.Keep(gone, AuditEvent{Kind: "written at once"})
	if len(writer.events) != 2 || writer.events[1].Kind != "written at once" || writer.events[1].ID == "" {
		t.Fatalf("events = %+v", writer.events)
	}
	wantDropped(t, dropped, nil)
	writer.err = errUnavailable
	logger.Keep(t.Context(), AuditEvent{})
	wantDropped(t, dropped, map[string]int{"audit/write_failed": 1})
}

func TestAsyncLoggerMayBeMissing(t *testing.T) {
	logger := NewAsyncAuditLogger(nil, nil, LoggerConfig{})
	if logger != nil {
		t.Fatal("NewAsyncAuditLogger() returned a logger without a store")
	}
	logger.SetMetrics(&dropCounter{})
	if logger.Log(AuditEvent{}) {
		t.Fatal("a missing logger accepted an event")
	}
	logger.Keep(t.Context(), AuditEvent{})
	if err := logger.Close(t.Context()); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestCleanText(t *testing.T) {
	for _, test := range []struct {
		value string
		limit int
		want  string
	}{
		{"", 3, ""},
		{"abc", 3, "abc"},
		{"abcd", 3, "abc"},
		{"äöü", 3, "äöü"},
		{"äöüß", 3, "äöü"},
		{"a\x00b\xffc", 10, "ab\uFFFDc"},
		{"\x00\x00", 1, ""},
		{"abc", 0, ""},
	} {
		if got := CleanText(test.value, test.limit); got != test.want {
			t.Errorf("CleanText(%q, %d) = %q, want %q", test.value, test.limit, got, test.want)
		}
	}
}

func TestPreparedRowsFitTheirTables(t *testing.T) {
	long := strings.Repeat("ä\x00\xff", 5000)
	cut := func(limit int) string { return strings.Repeat("ä\uFFFD", limit/2) }
	at := time.Date(2026, 7, 1, 2, 0, 0, 123456789, time.FixedZone("", 7200))
	stored := time.Date(2026, 7, 1, 0, 0, 0, 123456000, time.UTC)

	entry := RequestLog{
		ID: long, RequestID: long, KeyID: long, Model: long, Modality: modality.Modality(long), InterfaceFamily: long, TokenSource: long,
		CacheStatus: long, FallbackModel: long, TraceID: long, Toolset: long, MCPBinding: long, CostSource: long, ErrorType: long,
		ProviderLatencyMs: -1, TotalLatencyMs: math.MaxInt, InputTokens: 7, StatusCode: 1000, CostNanos: -1, CreatedAt: at,
	}
	PrepareRequestLog(&entry)
	if want := (RequestLog{
		ID: cut(128), RequestID: cut(256), KeyID: cut(128), Model: cut(512), Modality: modality.Modality(cut(64)), InterfaceFamily: cut(64), TokenSource: cut(64),
		CacheStatus: cut(64), FallbackModel: cut(512), TraceID: cut(128), Toolset: cut(256), MCPBinding: cut(256), CostSource: cut(64), ErrorType: cut(256),
		ProviderLatencyMs: 0, TotalLatencyMs: math.MaxInt32, InputTokens: 7, StatusCode: 599, CostNanos: 0, CreatedAt: stored,
	}); entry != want {
		t.Errorf("request log = %+v", entry)
	}
	event := AuditEvent{ID: long, RequestID: long, ActorKeyID: long, Kind: long, ResourceType: long, ResourceID: long, CreatedAt: at}
	PrepareAuditEvent(&event)
	if want := (AuditEvent{
		ID: cut(128), RequestID: cut(256), ActorKeyID: cut(128), Kind: cut(128), ResourceType: cut(128), ResourceID: cut(256), MetadataJSON: "{}", CreatedAt: stored,
	}); event != want {
		t.Errorf("audit event = %+v", event)
	}

	// What a table requires gets a value.
	entry, event = RequestLog{}, AuditEvent{}
	PrepareRequestLog(&entry)
	PrepareAuditEvent(&event)
	if entry.ID == "" || time.Since(entry.CreatedAt) > time.Minute || event.ID == "" || time.Since(event.CreatedAt) > time.Minute {
		t.Errorf("rows without an ID or a time: %+v, %+v", entry, event)
	}
	entry.ID, entry.CreatedAt, event.ID, event.CreatedAt = "", time.Time{}, "", time.Time{}
	if want := (RequestLog{RequestID: "unknown", KeyID: "unknown", Model: "unknown", Modality: "unknown", StatusCode: 100}); entry != want {
		t.Errorf("empty request log = %+v", entry)
	}
	if want := (AuditEvent{Kind: "unknown", ResourceType: "unknown", ResourceID: "unknown", MetadataJSON: "{}"}); event != want {
		t.Errorf("empty audit event = %+v", event)
	}
}

func TestAuditMetadataFitsItsColumn(t *testing.T) {
	long := strings.Repeat("ä", 5000)
	cut := strings.Repeat("ä", maxAuditMetadataText)
	members := func(count, length int) string {
		var all []string
		for index := range count {
			all = append(all, fmt.Sprintf(`"%02d":"%s"`, index, strings.Repeat("a", length)))
		}
		return "{" + strings.Join(all, ",") + "}"
	}
	for name, test := range map[string]struct{ metadata, want string }{
		"none":                      {"", "{}"},
		"empty":                     {"{}", "{}"},
		"no JSON":                   {"{", cutAuditMetadata},
		"null":                      {"null", cutAuditMetadata},
		"no object":                 {`["a"]`, cutAuditMetadata},
		"other values":              {`{"a": 12345678901234567890, "b": [true, null, 0.10]}`, `{"a":12345678901234567890,"b":[true,null,0.10]}`},
		"NUL characters":            {`{"a\u0000b": "c\u0000", "d": [{"e": "\u0000"}]}`, `{"ab":"c","d":[{"e":""}]}`},
		"one long text among some":  {`{"a": "` + long + `", "b": ["` + long + `"], "c": "kept"}`, `{"a":"` + cut + `","b":["` + cut + `"],"c":"kept"}`},
		"as much as the column has": {members(8, 1014), members(8, 1014)},
		"one byte more":             {members(8, 1015), cutAuditMetadata},
	} {
		got := fitMetadata(test.metadata)
		if got != test.want {
			t.Errorf("%s: %d bytes %.60s, want %d bytes %.60s", name, len(got), got, len(test.want), test.want)
		}
	}
}
