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
CREATE INDEX IF NOT EXISTS idx_api_keys_owner_id ON api_keys(owner_id);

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
CREATE INDEX IF NOT EXISTS idx_virtual_keys_project_id ON virtual_keys(project_id);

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
CREATE INDEX IF NOT EXISTS idx_policies_project_id ON policies(project_id);

CREATE TABLE IF NOT EXISTS budgets (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL REFERENCES projects(id),
    name             TEXT NOT NULL,
    mode             TEXT NOT NULL,
    limit_usd        REAL NOT NULL DEFAULT 0,
    limit_requests   INTEGER NOT NULL DEFAULT 0,
    limit_file_bytes INTEGER NOT NULL DEFAULT 0,
    limit_file_count INTEGER NOT NULL DEFAULT 0,
    "window"         TEXT NOT NULL DEFAULT 'monthly',
    created_at       TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_budgets_project_id ON budgets(project_id);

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
    response_body   BLOB,
    created_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at      TIMESTAMP NOT NULL,
    PRIMARY KEY ("key", project_id, endpoint)
);
CREATE INDEX IF NOT EXISTS idx_idempotency_expires_at ON idempotency_keys(expires_at);

CREATE TABLE IF NOT EXISTS request_logs (
    id                    TEXT PRIMARY KEY,
    request_id            TEXT NOT NULL,
    key_id                TEXT NOT NULL,
    project_id            TEXT,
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
    cost_nanos            INTEGER NOT NULL DEFAULT 0,
    cost_source           TEXT,
    status_code           INTEGER NOT NULL,
    error_type            TEXT,
    created_at            TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_request_logs_key_id ON request_logs(key_id);
CREATE INDEX IF NOT EXISTS idx_request_logs_project_id ON request_logs(project_id);
CREATE INDEX IF NOT EXISTS idx_request_logs_created_at ON request_logs(created_at);

CREATE TABLE IF NOT EXISTS audit_events (
    id            TEXT PRIMARY KEY,
    project_id    TEXT,
    request_id    TEXT NOT NULL DEFAULT '',
    actor_key_id  TEXT,
    kind          TEXT NOT NULL,
    resource_type TEXT NOT NULL,
    resource_id   TEXT NOT NULL,
    metadata_json TEXT NOT NULL DEFAULT '{}',
    created_at    TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_audit_events_project_id ON audit_events(project_id);

CREATE TABLE IF NOT EXISTS files (
    polaris_id        TEXT PRIMARY KEY,
    project_id        TEXT NOT NULL REFERENCES projects(id),
    key_id            TEXT NOT NULL,
    sha256            TEXT NOT NULL,
    size              INTEGER NOT NULL,
    mime_type         TEXT NOT NULL,
    original_filename TEXT NOT NULL,
    purpose           TEXT NOT NULL,
    inline_bytes      BLOB,
    blob_key          TEXT,
    blob_namespace    TEXT NOT NULL DEFAULT '',
    metadata_json     TEXT NOT NULL DEFAULT '{}',
    lifecycle_state   TEXT NOT NULL DEFAULT 'active',
    created_at        TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at        TIMESTAMP,
    deleted_at        TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_files_project_id ON files(project_id);
CREATE INDEX IF NOT EXISTS idx_files_expires_at ON files(expires_at);

CREATE TABLE IF NOT EXISTS file_upload_claims (
    project_id       TEXT NOT NULL REFERENCES projects(id),
    idempotency_key  TEXT NOT NULL,
    input_hash       TEXT NOT NULL,
    polaris_id       TEXT NOT NULL UNIQUE,
    lease_token      INTEGER NOT NULL DEFAULT 1,
    lease_expires_at TIMESTAMP NOT NULL,
    expires_at       TIMESTAMP NOT NULL,
    completed_at     TIMESTAMP,
    created_at       TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (project_id, idempotency_key)
);
CREATE INDEX IF NOT EXISTS idx_file_upload_claims_expiry ON file_upload_claims(expires_at);

CREATE TABLE IF NOT EXISTS file_provider_handles (
    polaris_id             TEXT NOT NULL REFERENCES files(polaris_id) ON DELETE CASCADE,
    provider               TEXT NOT NULL,
    provider_namespace     TEXT NOT NULL,
    provider_cleanup_scope TEXT NOT NULL,
    model_id               TEXT NOT NULL,
    operation              TEXT NOT NULL,
    provider_file_id       TEXT NOT NULL,
    purpose                TEXT NOT NULL,
    size_bytes             INTEGER NOT NULL,
    mime_type              TEXT NOT NULL,
    expires_at             TIMESTAMP,
    created_at             TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    retired_at             TIMESTAMP,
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
    lease_expires_at       TIMESTAMP NOT NULL,
    created_at             TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (polaris_id, provider_namespace)
);
CREATE INDEX IF NOT EXISTS idx_fpmc_lease ON file_provider_materialization_claims(lease_expires_at);

CREATE TABLE IF NOT EXISTS file_cleanup_tasks (
    id                     TEXT PRIMARY KEY,
    project_id             TEXT NOT NULL,
    polaris_id             TEXT NOT NULL REFERENCES files(polaris_id) ON DELETE CASCADE,
    kind                   TEXT NOT NULL,
    blob_key               TEXT,
    blob_namespace         TEXT,
    provider               TEXT,
    provider_namespace     TEXT,
    provider_cleanup_scope TEXT,
    provider_file_id       TEXT,
    provider_expires_at    TIMESTAMP,
    model_id               TEXT,
    operation              TEXT,
    purpose                TEXT,
    attempt_count          INTEGER NOT NULL DEFAULT 0,
    available_at           TIMESTAMP NOT NULL,
    lease_token            INTEGER NOT NULL DEFAULT 0,
    lease_expires_at       TIMESTAMP,
    last_error             TEXT,
    created_at             TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    completed_at           TIMESTAMP
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_file_cleanup_blob_unique
    ON file_cleanup_tasks(polaris_id, blob_key) WHERE kind = 'blob';
CREATE UNIQUE INDEX IF NOT EXISTS idx_file_cleanup_provider_unique
    ON file_cleanup_tasks(polaris_id, provider_namespace, provider_file_id) WHERE kind = 'provider';
CREATE INDEX IF NOT EXISTS idx_file_cleanup_claim
    ON file_cleanup_tasks(available_at, created_at, id) WHERE completed_at IS NULL;
