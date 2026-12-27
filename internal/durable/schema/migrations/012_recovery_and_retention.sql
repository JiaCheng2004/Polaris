-- Hard budgets. A reservation is identified by its id alone, and its lines
-- cost what the reservation cost.
ALTER TABLE hard_budget_reservations
    DROP COLUMN operation_id,
    DROP COLUMN input_hash;
ALTER TABLE hard_budget_reservation_lines
    DROP COLUMN settled_nanos;
DROP INDEX hard_budget_reservations_dispatched_expiry_idx;
DROP INDEX hard_budget_reservation_lines_window_idx;
-- A window had two unique keys, and INSERT ... ON CONFLICT resolves conflicts on
-- one only: requests that opened a window at the same moment failed on the other.
ALTER TABLE hard_budget_reservation_lines
    DROP CONSTRAINT hard_budget_reservation_lines_window_fk;
ALTER TABLE hard_budget_windows
    DROP CONSTRAINT hard_budget_windows_pkey,
    DROP CONSTRAINT hard_budget_windows_project_id_budget_id_window_start_key,
    ADD PRIMARY KEY (project_id, budget_id, window_start);
ALTER TABLE hard_budget_reservation_lines
    ADD CONSTRAINT hard_budget_reservation_lines_window_fk
        FOREIGN KEY (project_id, budget_id, window_start)
        REFERENCES hard_budget_windows (project_id, budget_id, window_start) ON DELETE RESTRICT;
CREATE INDEX hard_budget_reservations_finished_idx
    ON hard_budget_reservations (expires_at)
    WHERE state <> 'held';

-- Realtime sessions. Every capability names its provider revision; one that
-- does not can no longer be claimed.
UPDATE realtime_session_claims SET provider_revision = 'unknown' WHERE provider_revision IS NULL;
ALTER TABLE realtime_session_claims ALTER COLUMN provider_revision SET NOT NULL;
DROP INDEX realtime_session_claims_project_created_idx;
CREATE INDEX realtime_session_claims_terminal_idx
    ON realtime_session_claims (terminal_at)
    WHERE terminal_at IS NOT NULL;

-- Jobs are deleted by age. Their primary and unique keys serve every other query.
ALTER TABLE jobs DROP COLUMN expires_at;
DROP INDEX jobs_tenant_created_idx;
DROP INDEX jobs_active_idx;
DROP INDEX job_tasks_job_idx;
CREATE INDEX jobs_created_idx ON jobs (created_at);

-- Files. The address that a file came from may contain a signature, which gives access to it.
ALTER TABLE files DROP COLUMN origin_url;
-- A provider file that has expired needs no deletion.
ALTER TABLE file_cleanup_tasks ADD COLUMN provider_expires_at TIMESTAMPTZ;
UPDATE file_cleanup_tasks AS task
SET provider_expires_at = handle.expires_at
FROM file_provider_handles AS handle
WHERE handle.polaris_id = task.polaris_id
  AND handle.provider_namespace = task.provider_namespace
  AND handle.provider_file_id = task.provider_file_id;
-- Deleting a file deletes all of its tasks, finished ones too.
DROP INDEX file_cleanup_tasks_file_incomplete_idx;
CREATE INDEX file_cleanup_tasks_file_idx ON file_cleanup_tasks (polaris_id);
DROP INDEX file_provider_handles_active_scope_idx;
DROP INDEX file_provider_handles_expiry_idx;
DROP INDEX files_lifecycle_expiry_idx;
DROP INDEX files_sha256_idx;
DROP INDEX files_project_created_idx;
CREATE INDEX files_project_active_idx
    ON files (project_id, polaris_id DESC)
    WHERE lifecycle_state = 'active';
CREATE INDEX files_staging_idx
    ON files (created_at, polaris_id)
    WHERE lifecycle_state = 'staging';

-- Telemetry. Every query names a project or a key.
DROP INDEX audit_events_kind_created_idx;
DROP INDEX request_logs_model_created_idx;
DROP INDEX request_logs_principal_created_idx;
