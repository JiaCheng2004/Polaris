-- Durable, content-aware file-upload idempotency. A staging files row is the
-- byte/count reservation; this claim serializes retries before external S3
-- mutation and keeps the candidate Polaris id stable across crash recovery.

CREATE TABLE file_upload_claims (
    project_id       UUID NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    idempotency_key  TEXT NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 255),
    input_hash       TEXT NOT NULL CHECK (input_hash ~ '^[a-f0-9]{64}$'),
    polaris_id       TEXT NOT NULL UNIQUE CHECK (polaris_id <> ''),
    lease_token      BIGINT NOT NULL DEFAULT 1 CHECK (lease_token > 0),
    lease_expires_at TIMESTAMPTZ NOT NULL,
    expires_at       TIMESTAMPTZ NOT NULL,
    completed_at     TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (project_id, idempotency_key),
    CHECK (expires_at > lease_expires_at OR completed_at IS NOT NULL)
);

CREATE INDEX file_upload_claims_expiry_idx
    ON file_upload_claims (expires_at, project_id, idempotency_key);

CREATE INDEX files_project_admission_idx
    ON files (project_id, lifecycle_state)
    WHERE deleted_at IS NULL AND lifecycle_state IN ('active', 'staging');
