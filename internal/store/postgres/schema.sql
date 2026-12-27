-- The tables of evaluation mode. The production tables are in
-- internal/durable/schema.

-- Tables of earlier versions that need more than a new column.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('request_logs') AND attname = 'estimated_cost')
       AND NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('request_logs') AND attname = 'cost_nanos')
    THEN
        ALTER TABLE request_logs ADD COLUMN cost_nanos BIGINT NOT NULL DEFAULT 0;
        UPDATE request_logs SET cost_nanos = ROUND(estimated_cost * 1000000000) WHERE estimated_cost > 0;
    END IF;
    -- These provider handles do not name the account that holds the file, so
    -- nothing can use or delete it.
    IF EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('file_provider_handles') AND attname = 'provider_file_id')
       AND NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('file_provider_handles') AND attname = 'provider_namespace')
    THEN
        ALTER TABLE file_provider_handles RENAME TO file_provider_handles_unscoped;
    END IF;
END
$$;

CREATE TABLE IF NOT EXISTS projects (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    description TEXT,
    created_at  TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    archived_at TIMESTAMP
);

CREATE TABLE IF NOT EXISTS api_keys (
    id             TEXT PRIMARY KEY,
    name           TEXT NOT NULL,
    key_hash       TEXT NOT NULL UNIQUE,
    key_prefix     TEXT NOT NULL,
    owner_id       TEXT,
    rate_limit     TEXT,
    allowed_models TEXT NOT NULL DEFAULT '["*"]',
    is_admin       BOOLEAN NOT NULL DEFAULT FALSE,
    created_at     TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at   TIMESTAMP,
    expires_at     TIMESTAMP,
    is_revoked     BOOLEAN NOT NULL DEFAULT FALSE
);

CREATE TABLE IF NOT EXISTS virtual_keys (
    id                 TEXT PRIMARY KEY,
    project_id         TEXT NOT NULL REFERENCES projects(id),
    name               TEXT NOT NULL,
    key_hash           TEXT NOT NULL UNIQUE,
    key_prefix         TEXT NOT NULL,
    rate_limit         TEXT,
    allowed_models     TEXT NOT NULL DEFAULT '["*"]',
    allowed_modalities TEXT NOT NULL DEFAULT '[]',
    allowed_toolsets   TEXT NOT NULL DEFAULT '[]',
    allowed_mcp        TEXT NOT NULL DEFAULT '[]',
    is_admin           BOOLEAN NOT NULL DEFAULT FALSE,
    created_at         TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at       TIMESTAMP,
    expires_at         TIMESTAMP,
    is_revoked         BOOLEAN NOT NULL DEFAULT FALSE
);

CREATE TABLE IF NOT EXISTS policies (
    id                 TEXT PRIMARY KEY,
    project_id         TEXT NOT NULL REFERENCES projects(id),
    name               TEXT NOT NULL,
    description        TEXT,
    allowed_models     TEXT NOT NULL DEFAULT '["*"]',
    allowed_modalities TEXT NOT NULL DEFAULT '[]',
    allowed_toolsets   TEXT NOT NULL DEFAULT '[]',
    allowed_mcp        TEXT NOT NULL DEFAULT '[]',
    created_at         TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS budgets (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL REFERENCES projects(id),
    name             TEXT NOT NULL,
    mode             TEXT NOT NULL,
    limit_usd        DOUBLE PRECISION NOT NULL DEFAULT 0,
    limit_requests   BIGINT NOT NULL DEFAULT 0,
    limit_file_bytes BIGINT NOT NULL DEFAULT 0,
    limit_file_count BIGINT NOT NULL DEFAULT 0,
    "window"         TEXT NOT NULL DEFAULT 'monthly',
    created_at       TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS tool_definitions (
    id             TEXT PRIMARY KEY,
    name           TEXT NOT NULL UNIQUE,
    description    TEXT,
    implementation TEXT NOT NULL,
    input_schema   TEXT NOT NULL DEFAULT '{}',
    enabled        BOOLEAN NOT NULL DEFAULT TRUE,
    created_at     TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS toolsets (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    description TEXT,
    tool_ids    TEXT NOT NULL DEFAULT '[]',
    created_at  TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS mcp_bindings (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL UNIQUE,
    kind         TEXT NOT NULL,
    upstream_url TEXT,
    toolset_id   TEXT REFERENCES toolsets(id),
    headers_json TEXT NOT NULL DEFAULT '{}',
    enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS idempotency_keys (
    "key"           TEXT NOT NULL,
    project_id      TEXT NOT NULL, -- the ID of the credential that sent the request
    endpoint        TEXT NOT NULL,
    request_hash    TEXT NOT NULL,
    response_status INTEGER NOT NULL,
    response_body   BYTEA,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at      TIMESTAMPTZ NOT NULL,
    PRIMARY KEY ("key", project_id, endpoint)
);

CREATE TABLE IF NOT EXISTS request_logs (
    id                    TEXT PRIMARY KEY,
    request_id            TEXT NOT NULL,
    organization_id       TEXT,
    key_id                TEXT NOT NULL,
    project_id            TEXT,
    principal_id          TEXT,
    model                 TEXT NOT NULL,
    modality              TEXT NOT NULL,
    interface_family      TEXT,
    token_source          TEXT,
    cache_status          TEXT,
    fallback_model        TEXT,
    trace_id              TEXT,
    toolset               TEXT,
    mcp_binding           TEXT,
    provider_latency_ms   INTEGER,
    total_latency_ms      INTEGER,
    input_tokens          INTEGER,
    output_tokens         INTEGER,
    total_tokens          INTEGER,
    cached_input_tokens   INTEGER NOT NULL DEFAULT 0,
    cache_write_5m_tokens INTEGER NOT NULL DEFAULT 0,
    cache_write_1h_tokens INTEGER NOT NULL DEFAULT 0,
    cost_nanos            BIGINT NOT NULL DEFAULT 0,
    cost_source           TEXT,
    status_code           INTEGER NOT NULL,
    error_type            TEXT,
    created_at            TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS audit_events (
    id              TEXT PRIMARY KEY,
    organization_id TEXT,
    project_id      TEXT,
    request_id      TEXT NOT NULL DEFAULT '',
    actor_key_id    TEXT,
    kind            TEXT NOT NULL,
    resource_type   TEXT NOT NULL,
    resource_id     TEXT NOT NULL,
    metadata_json   TEXT NOT NULL DEFAULT '{}',
    created_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS files (
    polaris_id        TEXT PRIMARY KEY,
    organization_id   TEXT,
    project_id        TEXT NOT NULL REFERENCES projects(id),
    key_id            TEXT NOT NULL,
    sha256            TEXT NOT NULL,
    size              BIGINT NOT NULL,
    mime_type         TEXT NOT NULL,
    original_filename TEXT NOT NULL,
    purpose           TEXT NOT NULL,
    inline_bytes      BYTEA,
    blob_key          TEXT,
    blob_namespace    TEXT NOT NULL DEFAULT '',
    metadata_json     JSONB NOT NULL DEFAULT '{}'::jsonb,
    lifecycle_state   TEXT NOT NULL DEFAULT 'active',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at        TIMESTAMPTZ,
    deleted_at        TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS file_upload_claims (
    project_id       TEXT NOT NULL,
    idempotency_key  TEXT NOT NULL,
    input_hash       TEXT NOT NULL,
    polaris_id       TEXT NOT NULL UNIQUE,
    lease_token      BIGINT NOT NULL DEFAULT 1,
    lease_expires_at TIMESTAMPTZ NOT NULL,
    expires_at       TIMESTAMPTZ NOT NULL,
    completed_at     TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (project_id, idempotency_key)
);

CREATE TABLE IF NOT EXISTS file_provider_handles (
    polaris_id             TEXT NOT NULL REFERENCES files(polaris_id) ON DELETE CASCADE,
    provider               TEXT NOT NULL,
    provider_namespace     TEXT NOT NULL,
    provider_cleanup_scope TEXT NOT NULL,
    model_id               TEXT NOT NULL,
    operation              TEXT NOT NULL,
    provider_file_id       TEXT NOT NULL,
    purpose                TEXT NOT NULL,
    size_bytes             BIGINT NOT NULL,
    mime_type              TEXT NOT NULL,
    expires_at             TIMESTAMPTZ,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    retired_at             TIMESTAMPTZ,
    PRIMARY KEY (polaris_id, provider_namespace)
);

CREATE TABLE IF NOT EXISTS file_provider_materialization_claims (
    polaris_id             TEXT NOT NULL REFERENCES files(polaris_id) ON DELETE RESTRICT,
    provider_namespace     TEXT NOT NULL,
    claim_id               TEXT NOT NULL UNIQUE,
    provider               TEXT NOT NULL,
    provider_cleanup_scope TEXT NOT NULL,
    model_id               TEXT NOT NULL,
    operation              TEXT NOT NULL,
    purpose                TEXT NOT NULL,
    lease_expires_at       TIMESTAMPTZ NOT NULL,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (polaris_id, provider_namespace)
);

CREATE TABLE IF NOT EXISTS file_cleanup_tasks (
    id                     TEXT PRIMARY KEY,
    organization_id        TEXT,
    project_id             TEXT NOT NULL,
    polaris_id             TEXT NOT NULL REFERENCES files(polaris_id) ON DELETE CASCADE,
    kind                   TEXT NOT NULL,
    blob_key               TEXT,
    blob_namespace         TEXT,
    provider               TEXT,
    provider_namespace     TEXT,
    provider_cleanup_scope TEXT,
    provider_file_id       TEXT,
    provider_expires_at    TIMESTAMPTZ,
    model_id               TEXT,
    operation              TEXT,
    purpose                TEXT,
    attempt_count          INTEGER NOT NULL DEFAULT 0,
    available_at           TIMESTAMPTZ NOT NULL,
    lease_token            BIGINT NOT NULL DEFAULT 0,
    lease_expires_at       TIMESTAMPTZ,
    last_error             TEXT,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    completed_at           TIMESTAMPTZ
);

-- Columns that tables of earlier versions do not have.

ALTER TABLE budgets
    ADD COLUMN IF NOT EXISTS limit_file_bytes BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS limit_file_count BIGINT NOT NULL DEFAULT 0;

ALTER TABLE request_logs
    ADD COLUMN IF NOT EXISTS organization_id TEXT,
    ADD COLUMN IF NOT EXISTS project_id TEXT,
    ADD COLUMN IF NOT EXISTS principal_id TEXT,
    ADD COLUMN IF NOT EXISTS interface_family TEXT,
    ADD COLUMN IF NOT EXISTS token_source TEXT,
    ADD COLUMN IF NOT EXISTS cache_status TEXT,
    ADD COLUMN IF NOT EXISTS fallback_model TEXT,
    ADD COLUMN IF NOT EXISTS trace_id TEXT,
    ADD COLUMN IF NOT EXISTS toolset TEXT,
    ADD COLUMN IF NOT EXISTS mcp_binding TEXT,
    ADD COLUMN IF NOT EXISTS cost_source TEXT,
    ADD COLUMN IF NOT EXISTS cached_input_tokens INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS cache_write_5m_tokens INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS cache_write_1h_tokens INTEGER NOT NULL DEFAULT 0;

ALTER TABLE audit_events
    ADD COLUMN IF NOT EXISTS organization_id TEXT,
    ADD COLUMN IF NOT EXISTS request_id TEXT NOT NULL DEFAULT '';

-- An address from which a file came can be signed, so that whoever reads it can
-- fetch the file.
ALTER TABLE files
    DROP COLUMN IF EXISTS origin_url,
    ADD COLUMN IF NOT EXISTS organization_id TEXT,
    ADD COLUMN IF NOT EXISTS blob_namespace TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS lifecycle_state TEXT NOT NULL DEFAULT 'active';

ALTER TABLE file_upload_claims
    ADD COLUMN IF NOT EXISTS lease_token BIGINT NOT NULL DEFAULT 1;

ALTER TABLE file_cleanup_tasks
    ADD COLUMN IF NOT EXISTS provider_expires_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_api_keys_owner_id ON api_keys(owner_id);
CREATE INDEX IF NOT EXISTS idx_virtual_keys_project_id ON virtual_keys(project_id);
CREATE INDEX IF NOT EXISTS idx_policies_project_id ON policies(project_id);
CREATE INDEX IF NOT EXISTS idx_budgets_project_id ON budgets(project_id);
CREATE INDEX IF NOT EXISTS idx_idempotency_expires_at ON idempotency_keys(expires_at);
CREATE INDEX IF NOT EXISTS idx_request_logs_key_id ON request_logs(key_id);
CREATE INDEX IF NOT EXISTS idx_request_logs_project_id ON request_logs(project_id);
CREATE INDEX IF NOT EXISTS idx_request_logs_created_at ON request_logs(created_at);
CREATE INDEX IF NOT EXISTS idx_audit_events_project_id ON audit_events(project_id);
CREATE INDEX IF NOT EXISTS idx_files_project_id ON files(project_id);
CREATE INDEX IF NOT EXISTS idx_files_expires_at ON files(expires_at);
CREATE INDEX IF NOT EXISTS idx_file_upload_claims_expiry ON file_upload_claims(expires_at);
CREATE INDEX IF NOT EXISTS idx_fpmc_lease ON file_provider_materialization_claims(lease_expires_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_file_cleanup_blob_unique
    ON file_cleanup_tasks(polaris_id, blob_key) WHERE kind = 'blob';
CREATE UNIQUE INDEX IF NOT EXISTS idx_file_cleanup_provider_unique
    ON file_cleanup_tasks(polaris_id, provider_namespace, provider_file_id) WHERE kind = 'provider';
CREATE INDEX IF NOT EXISTS idx_file_cleanup_claim
    ON file_cleanup_tasks(available_at, created_at, id) WHERE completed_at IS NULL;
