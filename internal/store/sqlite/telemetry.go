package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/internal/sqlstore"
)

// LogRequestBatch stores all rows or none. Rows with a stored ID are skipped.
func (s *Store) LogRequestBatch(ctx context.Context, logs []store.RequestLog) error {
	return insertRows(ctx, s.db, logs, func(tx *sql.Tx, entry *store.RequestLog) error {
		store.PrepareRequestLog(entry)
		_, err := sqlstore.Exec(ctx, tx, "insert request log", `
			INSERT INTO request_logs (id, request_id, key_id, project_id, model, modality,
				interface_family, token_source, cache_status, fallback_model, trace_id, toolset, mcp_binding,
				provider_latency_ms, total_latency_ms, input_tokens, output_tokens, total_tokens,
				cached_input_tokens, cache_write_5m_tokens, cache_write_1h_tokens,
				cost_nanos, cost_source, status_code, error_type, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26)
			ON CONFLICT (id) DO NOTHING
		`, entry.ID, entry.RequestID, entry.KeyID, sqlstore.NullString(entry.ProjectID), entry.Model, string(entry.Modality),
			sqlstore.NullString(entry.InterfaceFamily), sqlstore.NullString(entry.TokenSource), sqlstore.NullString(entry.CacheStatus),
			sqlstore.NullString(entry.FallbackModel), sqlstore.NullString(entry.TraceID), sqlstore.NullString(entry.Toolset),
			sqlstore.NullString(entry.MCPBinding), entry.ProviderLatencyMs, entry.TotalLatencyMs,
			entry.InputTokens, entry.OutputTokens, entry.TotalTokens,
			entry.CachedInputTokens, entry.CacheWrite5mTokens, entry.CacheWrite1hTokens,
			entry.CostNanos, sqlstore.NullString(entry.CostSource), entry.StatusCode, sqlstore.NullString(entry.ErrorType), entry.CreatedAt)
		return err
	})
}

// LogAuditEvent stores one event.
func (s *Store) LogAuditEvent(ctx context.Context, event store.AuditEvent) error {
	return s.LogAuditEventBatch(ctx, []store.AuditEvent{event})
}

// LogAuditEventBatch stores all events or none. Events with a stored ID are
// skipped.
func (s *Store) LogAuditEventBatch(ctx context.Context, events []store.AuditEvent) error {
	return insertRows(ctx, s.db, events, func(tx *sql.Tx, event *store.AuditEvent) error {
		store.PrepareAuditEvent(event)
		_, err := sqlstore.Exec(ctx, tx, "insert audit event", `
			INSERT INTO audit_events (id, project_id, request_id, actor_key_id, kind, resource_type, resource_id, metadata_json, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (id) DO NOTHING
		`, event.ID, sqlstore.NullString(event.ProjectID), event.RequestID, sqlstore.NullString(event.ActorKeyID),
			event.Kind, event.ResourceType, event.ResourceID, event.MetadataJSON, event.CreatedAt)
		return err
	})
}

func insertRows[T any](ctx context.Context, db *sql.DB, rows []T, insert func(*sql.Tx, *T) error) error {
	if len(rows) == 0 {
		return nil
	}
	return sqlstore.InTx(ctx, db, func(tx *sql.Tx) error {
		for index := range rows {
			if err := insert(tx, &rows[index]); err != nil {
				return err
			}
		}
		return nil
	})
}

// PurgeRequestLogs deletes up to limit rows, the oldest first.
func (s *Store) PurgeRequestLogs(ctx context.Context, olderThan time.Time, limit int) (int64, error) {
	return s.purge(ctx, "purge request logs", `
		DELETE FROM request_logs WHERE id IN (
			SELECT id FROM request_logs WHERE created_at < $1 ORDER BY created_at, id LIMIT $2
		)
	`, olderThan, limit)
}

// PurgeAuditEvents deletes up to limit rows, the oldest first.
func (s *Store) PurgeAuditEvents(ctx context.Context, olderThan time.Time, limit int) (int64, error) {
	return s.purge(ctx, "purge audit events", `
		DELETE FROM audit_events WHERE id IN (
			SELECT id FROM audit_events WHERE created_at < $1 ORDER BY created_at, id LIMIT $2
		)
	`, olderThan, limit)
}

func (s *Store) purge(ctx context.Context, action, statement string, before time.Time, limit int) (int64, error) {
	if err := sqlstore.CheckLimit(limit); err != nil {
		return 0, fmt.Errorf("%s: %w", action, err)
	}
	return sqlstore.Exec(ctx, s.db, action, statement, sqlstore.Time(before), limit)
}
