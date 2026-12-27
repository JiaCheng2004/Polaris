package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

type droppedRows struct{ atomic.Int64 }

func (dropped *droppedRows) IncUsageDropped(string, string) { dropped.Add(1) }

func TestTelemetryBatchTakesOneStatement(t *testing.T) {
	statements := &statementCounter{}
	database := storeOnPool(t, productionPool(t, statements.attach))
	logs, events := make([]store.RequestLog, 100), make([]store.AuditEvent, 100)
	for name, write := range map[string]func() error{
		"request logs": func() error { return database.LogRequestBatch(t.Context(), logs) },
		"audit events": func() error { return database.LogAuditEventBatch(t.Context(), events) },
	} {
		before := statements.count.Load()
		if err := write(); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if used := statements.count.Load() - before; used != 1 {
			t.Errorf("100 %s took %d statements, want 1", name, used)
		}
	}
}

// Clients and providers choose some of the values, and none may cost the record of a
// request.
func TestAnyValueFitsTheTelemetryTables(t *testing.T) {
	pool := productionPool(t)
	owner := seedTenant(t, pool)
	principalID := seedServiceAccount(t, pool, owner)
	database := storeOnPool(t, pool)
	texts := []string{"", "\x00", "a", strings.Repeat("ä\x00\xff\n\"\\u0000", 5000)}
	numbers := []int64{0, -1, math.MinInt64, math.MaxInt64}
	rows := 0
	for _, text := range texts {
		for _, number := range numbers {
			var entry store.RequestLog
			var event store.AuditEvent
			fill(&entry, text, number)
			fill(&event, text, number)
			entry.ID, entry.OrganizationID, entry.ProjectID, entry.PrincipalID = "", owner.organizationID, owner.projectID, principalID
			event.ID, event.OrganizationID, event.ProjectID = "", owner.organizationID, owner.projectID
			metadata, err := json.Marshal(map[string]any{text: []string{text, text}})
			if err != nil {
				t.Fatal(err)
			}
			structured := event
			structured.MetadataJSON = string(metadata)
			if err := database.LogRequestBatch(t.Context(), []store.RequestLog{entry}); err != nil {
				t.Errorf("request log with %.20q and %d: %v", text, number, err)
			}
			if err := database.LogAuditEventBatch(t.Context(), []store.AuditEvent{event, structured}); err != nil {
				t.Errorf("audit events with %.20q and %d: %v", text, number, err)
			}
			rows++
		}
	}
	if stored := queryValue[int](t, pool, `SELECT COUNT(*) FROM request_logs`); stored != rows {
		t.Errorf("%d request logs, want %d", stored, rows)
	}
	if stored := queryValue[int](t, pool, `SELECT COUNT(*) FROM audit_events`); stored != 2*rows {
		t.Errorf("%d audit events, want %d", stored, 2*rows)
	}
}

// fill sets every text and every number of a row.
func fill(row any, text string, number int64) {
	value := reflect.ValueOf(row).Elem()
	for _, field := range value.Fields() {
		switch field.Kind() {
		case reflect.String:
			field.SetString(text)
		case reflect.Int, reflect.Int64:
			field.SetInt(number)
		}
	}
}

// A row can be refused although its values fit, for example because its project
// is gone.
func TestRefusedTelemetryRowCostsNoOtherRow(t *testing.T) {
	pool := productionPool(t)
	owner := seedTenant(t, pool)
	principalID := seedServiceAccount(t, pool, owner)
	database := storeOnPool(t, pool)
	logger := slog.New(slog.DiscardHandler)
	dropped := &droppedRows{}

	requests := store.NewAsyncRequestLogger(database, logger, store.LoggerConfig{})
	requests.SetMetrics(dropped)
	audit := store.NewAsyncAuditLogger(database, logger, store.LoggerConfig{})
	audit.SetMetrics(dropped)
	const rows, refused = 100, 2
	for row := range rows {
		entry := store.RequestLog{
			RequestID: fmt.Sprint(row), OrganizationID: owner.organizationID, ProjectID: owner.projectID, PrincipalID: principalID,
		}
		event := store.AuditEvent{RequestID: fmt.Sprint(row), OrganizationID: owner.organizationID, ProjectID: owner.projectID}
		if row%60 == 7 {
			entry.PrincipalID, event.ProjectID = uuid.New().String(), uuid.New().String()
		}
		if !requests.Log(entry) || !audit.Log(event) {
			t.Fatalf("row %d was not accepted", row)
		}
	}
	for _, closeLogger := range []func(context.Context) error{requests.Close, audit.Close} {
		if err := closeLogger(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"request_logs", "audit_events"} {
		if stored := queryValue[int](t, pool, `SELECT COUNT(*) FROM `+table); stored != rows-refused {
			t.Errorf("%s has %d rows, want %d", table, stored, rows-refused)
		}
	}
	if got := dropped.Load(); got != 2*refused {
		t.Errorf("%d rows were counted as dropped, want %d", got, 2*refused)
	}

	// An outage is not the fault of a row.
	pool.Close()
	if err := database.LogRequestBatch(t.Context(), []store.RequestLog{{}}); err == nil || errors.Is(err, store.ErrRowRejected) {
		t.Errorf("write without database: error = %v", err)
	}
}

func TestTelemetryRetentionSkipsLockedRows(t *testing.T) {
	pool := productionPool(t)
	database := storeOnPool(t, pool)
	old := time.Date(2025, time.December, 1, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"1", "2", "3"} {
		if err := database.LogRequestBatch(t.Context(), []store.RequestLog{{ID: id, CreatedAt: old}}); err != nil {
			t.Fatal(err)
		}
		if err := database.LogAuditEvent(t.Context(), store.AuditEvent{ID: id, CreatedAt: old}); err != nil {
			t.Fatal(err)
		}
	}
	locks, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locks.Rollback(context.Background()) }()
	for _, table := range []string{"request_logs", "audit_events"} {
		if _, err := locks.Exec(t.Context(), `SELECT id FROM `+table+` WHERE id = '1' FOR UPDATE`); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for name, purge := range map[string]func(context.Context, time.Time, int) (int64, error){
		"request logs": database.PurgeRequestLogs,
		"audit events": database.PurgeAuditEvents,
	} {
		if purged, err := purge(ctx, old.Add(time.Hour), 10); err != nil || purged != 2 {
			t.Errorf("purged %d %s, %v; want the 2 rows that are not locked", purged, name, err)
		}
	}
}
