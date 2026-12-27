-- File deletion is a durable saga.  A file first becomes inaccessible, while
-- every external object deletion is represented by a leased cleanup task in
-- the same transaction.  The metadata row is removed only after all tasks are
-- complete.

-- Pre-v5 rows did not persist the credential/deployment namespace required to
-- prove which external authority can delete an object. Refuse an ambiguous
-- upgrade instead of manufacturing an unscoped handle that could leak data or
-- be deleted with the wrong account. Operators must drain legacy external
-- files with the prior release before applying v5; inline-only rows are safe.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM files WHERE blob_key IS NOT NULL)
       OR EXISTS (SELECT 1 FROM file_provider_handles) THEN
        RAISE EXCEPTION 'file lifecycle v5 requires legacy blob objects and provider handles to be drained before migration';
    END IF;
END
$$;

ALTER TABLE files
    ADD COLUMN blob_namespace TEXT NOT NULL DEFAULT '',
    ADD COLUMN lifecycle_state TEXT NOT NULL DEFAULT 'active';

ALTER TABLE files
    ADD CONSTRAINT files_lifecycle_state_check
        CHECK (lifecycle_state IN ('staging', 'active', 'deleting')),
    ADD CONSTRAINT files_lifecycle_deleted_check
        CHECK ((lifecycle_state = 'deleting') = (deleted_at IS NOT NULL)),
    ADD CONSTRAINT files_scope_id_unique
        UNIQUE (organization_id, project_id, polaris_id);

CREATE INDEX files_lifecycle_expiry_idx
    ON files (lifecycle_state, expires_at, polaris_id)
    WHERE lifecycle_state IN ('staging', 'active') AND expires_at IS NOT NULL;

ALTER TABLE file_provider_handles
    ADD COLUMN provider_namespace TEXT NOT NULL DEFAULT 'legacy_unscoped',
    ADD COLUMN provider_cleanup_scope TEXT NOT NULL DEFAULT 'legacy_unscoped',
    ADD COLUMN model_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN operation TEXT NOT NULL DEFAULT 'file_materialize',
    ADD COLUMN retired_at TIMESTAMPTZ;

ALTER TABLE file_provider_handles DROP CONSTRAINT file_provider_handles_pkey;
ALTER TABLE file_provider_handles
    ADD CONSTRAINT file_provider_handles_pkey
        PRIMARY KEY (polaris_id, provider_namespace);

CREATE INDEX file_provider_handles_active_scope_idx
    ON file_provider_handles (polaris_id, provider, model_id, operation, purpose)
    WHERE retired_at IS NULL;

CREATE TABLE file_cleanup_tasks (
    id                 TEXT PRIMARY KEY,
    organization_id    UUID NOT NULL,
    project_id         UUID NOT NULL,
    polaris_id         TEXT NOT NULL,
    kind               TEXT NOT NULL CHECK (kind IN ('blob', 'provider')),
    blob_key           TEXT,
    blob_namespace     TEXT,
    provider           TEXT,
    provider_namespace TEXT,
    provider_cleanup_scope TEXT,
    provider_file_id   TEXT,
    model_id           TEXT,
    operation          TEXT,
    purpose            TEXT,
    attempt_count      INTEGER NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    available_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    lease_token        BIGINT NOT NULL DEFAULT 0 CHECK (lease_token >= 0),
    lease_expires_at   TIMESTAMPTZ,
    last_error         TEXT,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    completed_at       TIMESTAMPTZ,
    CONSTRAINT file_cleanup_tasks_file_fk
        FOREIGN KEY (organization_id, project_id, polaris_id)
        REFERENCES files (organization_id, project_id, polaris_id) ON DELETE CASCADE,
    CHECK (
        (kind = 'blob' AND blob_key IS NOT NULL AND blob_namespace IS NOT NULL
            AND provider IS NULL AND provider_namespace IS NULL AND provider_cleanup_scope IS NULL AND provider_file_id IS NULL
            AND model_id IS NULL AND operation IS NULL AND purpose IS NULL)
        OR
        (kind = 'provider' AND blob_key IS NULL AND blob_namespace IS NULL
            AND provider IS NOT NULL AND provider_namespace IS NOT NULL AND provider_cleanup_scope IS NOT NULL AND provider_file_id IS NOT NULL
            AND model_id IS NOT NULL AND operation IS NOT NULL AND purpose IS NOT NULL)
    ),
    CHECK (completed_at IS NULL OR lease_expires_at IS NULL)
);

CREATE UNIQUE INDEX file_cleanup_tasks_blob_unique_idx
    ON file_cleanup_tasks (polaris_id, blob_key)
    WHERE kind = 'blob';
CREATE UNIQUE INDEX file_cleanup_tasks_provider_unique_idx
    ON file_cleanup_tasks (polaris_id, provider_namespace, provider_file_id)
    WHERE kind = 'provider';
CREATE INDEX file_cleanup_tasks_claim_idx
    ON file_cleanup_tasks (available_at, created_at, id)
    WHERE completed_at IS NULL;
CREATE INDEX file_cleanup_tasks_file_incomplete_idx
    ON file_cleanup_tasks (polaris_id, id)
    WHERE completed_at IS NULL;
