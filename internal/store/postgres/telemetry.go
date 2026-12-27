package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/internal/sqlstore"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	requestLogColumns = `id, request_id, organization_id, key_id, project_id, principal_id, model, modality,
		interface_family, token_source, cache_status, fallback_model, trace_id, toolset, mcp_binding,
		provider_latency_ms, total_latency_ms, input_tokens, output_tokens, total_tokens,
		cached_input_tokens, cache_write_5m_tokens, cache_write_1h_tokens,
		cost_nanos, cost_source, status_code, error_type, created_at`
	auditEventColumns = `id, organization_id, project_id, request_id, actor_key_id, kind, resource_type, resource_id,
		metadata_json, created_at`
)

// LogRequestBatch stores all rows or none. Rows with a stored ID are skipped.
func (s *Store) LogRequestBatch(ctx context.Context, logs []store.RequestLog) error {
	for index := range logs {
		store.PrepareRequestLog(&logs[index])
	}
	return insertRows(ctx, s.db, "insert request logs", `
		INSERT INTO request_logs (`+requestLogColumns+`)
		SELECT `+requestLogColumns+` FROM jsonb_populate_recordset(NULL::request_logs, $1::jsonb)
		ON CONFLICT (id) DO NOTHING
	`, logs)
}

// auditEventRow is an audit event in the form of its table: empty references
// are NULL, and the metadata is an object.
type auditEventRow struct {
	store.AuditEvent
	ProjectID  string          `json:"project_id,omitempty"`
	ActorKeyID string          `json:"actor_key_id,omitempty"`
	Metadata   json.RawMessage `json:"metadata_json"`
}

// LogAuditEvent stores one event.
func (s *Store) LogAuditEvent(ctx context.Context, event store.AuditEvent) error {
	return s.LogAuditEventBatch(ctx, []store.AuditEvent{event})
}

// LogAuditEventBatch stores all events or none. Events with a stored ID are
// skipped.
func (s *Store) LogAuditEventBatch(ctx context.Context, events []store.AuditEvent) error {
	rows := make([]auditEventRow, len(events))
	for index := range events {
		event := &events[index]
		store.PrepareAuditEvent(event)
		rows[index] = auditEventRow{*event, event.ProjectID, event.ActorKeyID, json.RawMessage(event.MetadataJSON)}
	}
	return insertRows(ctx, s.db, "insert audit events", `
		INSERT INTO audit_events (`+auditEventColumns+`)
		SELECT `+auditEventColumns+` FROM jsonb_populate_recordset(NULL::audit_events, $1::jsonb)
		ON CONFLICT (id) DO NOTHING
	`, rows)
}

// insertRows sends all rows as one JSON parameter, so a batch takes one
// statement whatever its size.
func insertRows[T any](ctx context.Context, db *sql.DB, action, statement string, rows []T) error {
	if len(rows) == 0 {
		return nil
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		return fmt.Errorf("%s: %w: %w", action, store.ErrRowRejected, err)
	}
	_, err = sqlstore.Exec(ctx, db, action, statement, string(encoded))
	if refusesValues(err) {
		return fmt.Errorf("%w: %w", store.ErrRowRejected, err)
	}
	return err
}

// refusesValues reports whether the database refused the values of a statement,
// so that another attempt with the same values cannot succeed.
func refusesValues(err error) bool {
	const invalidData, violatedConstraint = "22", "23"
	var refusal *pgconn.PgError
	return errors.As(err, &refusal) &&
		(strings.HasPrefix(refusal.Code, invalidData) || strings.HasPrefix(refusal.Code, violatedConstraint))
}

// PurgeRequestLogs deletes up to limit rows, the oldest first.
func (s *Store) PurgeRequestLogs(ctx context.Context, olderThan time.Time, limit int) (int64, error) {
	return s.purge(ctx, "purge request logs", `
		DELETE FROM request_logs WHERE id IN (
			SELECT id FROM request_logs WHERE created_at < $1 ORDER BY created_at, id LIMIT $2 FOR UPDATE SKIP LOCKED
		)
	`, olderThan, limit)
}

// PurgeAuditEvents deletes up to limit rows, the oldest first.
func (s *Store) PurgeAuditEvents(ctx context.Context, olderThan time.Time, limit int) (int64, error) {
	return s.purge(ctx, "purge audit events", `
		DELETE FROM audit_events WHERE id IN (
			SELECT id FROM audit_events WHERE created_at < $1 ORDER BY created_at, id LIMIT $2 FOR UPDATE SKIP LOCKED
		)
	`, olderThan, limit)
}

func (s *Store) purge(ctx context.Context, action, statement string, before time.Time, limit int) (int64, error) {
	if err := sqlstore.CheckLimit(limit); err != nil {
		return 0, fmt.Errorf("%s: %w", action, err)
	}
	return sqlstore.Exec(ctx, s.db, action, statement, sqlstore.Time(before), limit)
}
