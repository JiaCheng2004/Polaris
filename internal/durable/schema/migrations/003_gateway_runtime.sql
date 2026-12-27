-- Runtime persistence owned by the production schema.  Evaluation-only key,
-- policy, and tool tables intentionally do not exist here: PostgreSQL uses the
-- organization/project/principal authority created in migration 002.

CREATE TABLE request_logs (
    id                    TEXT PRIMARY KEY,
    request_id            TEXT NOT NULL,
    organization_id       UUID,
    project_id            UUID,
    principal_id          UUID,
    key_id                TEXT NOT NULL,
    model                 TEXT NOT NULL,
    modality              TEXT NOT NULL,
    interface_family      TEXT,
    token_source          TEXT,
    cache_status          TEXT,
    fallback_model        TEXT,
    trace_id              TEXT,
    toolset               TEXT,
    mcp_binding           TEXT,
    provider_latency_ms   INTEGER NOT NULL DEFAULT 0 CHECK (provider_latency_ms >= 0),
    total_latency_ms      INTEGER NOT NULL DEFAULT 0 CHECK (total_latency_ms >= 0),
    input_tokens          INTEGER NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    output_tokens         INTEGER NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    total_tokens          INTEGER NOT NULL DEFAULT 0 CHECK (total_tokens >= 0),
    cached_input_tokens   INTEGER NOT NULL DEFAULT 0 CHECK (cached_input_tokens >= 0),
    cache_write_5m_tokens INTEGER NOT NULL DEFAULT 0 CHECK (cache_write_5m_tokens >= 0),
    cache_write_1h_tokens INTEGER NOT NULL DEFAULT 0 CHECK (cache_write_1h_tokens >= 0),
    cost_nanos            BIGINT NOT NULL DEFAULT 0 CHECK (cost_nanos >= 0),
    cost_source           TEXT,
    status_code           INTEGER NOT NULL CHECK (status_code BETWEEN 100 AND 599),
    error_type            TEXT,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT request_logs_membership_fk
        FOREIGN KEY (organization_id, project_id, principal_id)
        REFERENCES project_memberships (organization_id, project_id, principal_id) ON DELETE RESTRICT,
    CHECK ((project_id IS NULL) = (organization_id IS NULL)),
    CHECK ((project_id IS NULL) = (principal_id IS NULL))
);

CREATE INDEX request_logs_project_created_idx
    ON request_logs (project_id, created_at DESC, id);
CREATE INDEX request_logs_principal_created_idx
    ON request_logs (principal_id, created_at DESC, id);
CREATE INDEX request_logs_key_created_idx
    ON request_logs (key_id, created_at DESC, id);
CREATE INDEX request_logs_model_created_idx
    ON request_logs (model, created_at DESC, id);
CREATE INDEX request_logs_created_idx ON request_logs (created_at DESC, id);

CREATE TABLE files (
    polaris_id        TEXT PRIMARY KEY,
    organization_id   UUID NOT NULL,
    project_id        UUID NOT NULL,
    key_id            TEXT NOT NULL,
    sha256            TEXT NOT NULL CHECK (sha256 ~ '^[a-f0-9]{64}$'),
    size              BIGINT NOT NULL CHECK (size >= 0),
    mime_type         TEXT NOT NULL,
    original_filename TEXT NOT NULL,
    purpose           TEXT NOT NULL,
    origin_url        TEXT,
    inline_bytes      BYTEA,
    blob_key          TEXT,
    metadata_json     JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at        TIMESTAMPTZ,
    deleted_at        TIMESTAMPTZ,
    CONSTRAINT files_project_fk FOREIGN KEY (organization_id, project_id)
        REFERENCES projects (organization_id, id) ON DELETE RESTRICT,
    CHECK (jsonb_typeof(metadata_json) = 'object'),
    CHECK ((inline_bytes IS NULL) <> (blob_key IS NULL)),
    CHECK (inline_bytes IS NULL OR octet_length(inline_bytes) = size)
);

CREATE INDEX files_project_created_idx ON files (project_id, created_at DESC, polaris_id);
CREATE INDEX files_sha256_idx ON files (sha256);
CREATE INDEX files_expiry_idx ON files (expires_at, polaris_id) WHERE expires_at IS NOT NULL;

CREATE TABLE file_provider_handles (
    polaris_id       TEXT NOT NULL REFERENCES files (polaris_id) ON DELETE CASCADE,
    provider         TEXT NOT NULL,
    provider_file_id TEXT NOT NULL,
    purpose          TEXT NOT NULL,
    size_bytes       BIGINT NOT NULL CHECK (size_bytes >= 0),
    mime_type        TEXT NOT NULL,
    expires_at       TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (polaris_id, provider)
);

CREATE INDEX file_provider_handles_expiry_idx
    ON file_provider_handles (provider, expires_at) WHERE expires_at IS NOT NULL;

CREATE TABLE audit_events (
    id             TEXT PRIMARY KEY,
    organization_id UUID,
    project_id     UUID,
    actor_key_id   TEXT,
    kind           TEXT NOT NULL,
    resource_type  TEXT NOT NULL,
    resource_id    TEXT NOT NULL,
    metadata_json  JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT audit_events_project_fk FOREIGN KEY (organization_id, project_id)
        REFERENCES projects (organization_id, id) ON DELETE RESTRICT,
    CHECK (jsonb_typeof(metadata_json) = 'object'),
    CHECK ((project_id IS NULL) = (organization_id IS NULL))
);

CREATE INDEX audit_events_project_created_idx
    ON audit_events (project_id, created_at DESC, id);
CREATE INDEX audit_events_kind_created_idx
    ON audit_events (kind, created_at DESC, id);
