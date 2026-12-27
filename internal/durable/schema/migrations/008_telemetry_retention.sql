-- Retention workers delete the oldest rows in bounded batches. Matching
-- total-order indexes keep each batch index-driven and allow concurrent
-- replicas to divide work with FOR UPDATE SKIP LOCKED.
DROP INDEX request_logs_created_idx;
CREATE INDEX request_logs_created_idx
    ON request_logs (created_at DESC, id DESC);

CREATE INDEX audit_events_created_idx
    ON audit_events (created_at DESC, id DESC);
