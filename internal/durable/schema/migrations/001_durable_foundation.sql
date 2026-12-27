CREATE TABLE jobs (
    id                  UUID PRIMARY KEY,
    tenant_id           UUID NOT NULL,
    kind                TEXT NOT NULL CHECK (length(kind) BETWEEN 1 AND 128),
    payload_version     INTEGER NOT NULL CHECK (payload_version > 0),
    state               TEXT NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'canceled', 'indeterminate')),
    request_payload     JSONB NOT NULL DEFAULT '{}'::jsonb,
    result_payload      JSONB,
    error_code          TEXT,
    error_message       TEXT,
    cancel_requested_at TIMESTAMPTZ,
    version             BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    started_at          TIMESTAMPTZ,
    completed_at        TIMESTAMPTZ,
    expires_at          TIMESTAMPTZ,
    UNIQUE (tenant_id, id),
    CHECK (
        (state IN ('succeeded', 'failed', 'canceled', 'indeterminate') AND completed_at IS NOT NULL)
        OR
        (state IN ('queued', 'running') AND completed_at IS NULL)
    )
);

CREATE INDEX jobs_tenant_created_idx ON jobs (tenant_id, created_at DESC, id);
CREATE INDEX jobs_active_idx ON jobs (tenant_id, state, created_at, id)
    WHERE state IN ('queued', 'running', 'indeterminate');
CREATE INDEX jobs_expires_idx ON jobs (expires_at, id)
    WHERE expires_at IS NOT NULL;

CREATE TABLE job_tasks (
    id                UUID PRIMARY KEY,
    tenant_id         UUID NOT NULL,
    job_id            UUID NOT NULL,
    task_kind         TEXT NOT NULL CHECK (length(task_kind) BETWEEN 1 AND 128),
    dedupe_key        TEXT NOT NULL CHECK (length(dedupe_key) BETWEEN 1 AND 256),
    state             TEXT NOT NULL CHECK (state IN ('ready', 'leased', 'done', 'dead')),
    recovery_policy   TEXT NOT NULL CHECK (recovery_policy IN ('safe_retry', 'indeterminate')),
    run_after_cancel  BOOLEAN NOT NULL DEFAULT FALSE,
    priority          SMALLINT NOT NULL DEFAULT 0,
    payload           JSONB NOT NULL DEFAULT '{}'::jsonb,
    available_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    attempts          INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts      INTEGER NOT NULL CHECK (max_attempts > 0),
    lease_owner       TEXT,
    lease_token       TEXT,
    lease_expires_at  TIMESTAMPTZ,
    dispatched_at     TIMESTAMPTZ,
    last_error        TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    completed_at      TIMESTAMPTZ,
    CONSTRAINT job_tasks_job_fk FOREIGN KEY (tenant_id, job_id)
        REFERENCES jobs (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT job_tasks_dedupe UNIQUE (tenant_id, job_id, dedupe_key),
    CHECK (attempts <= max_attempts),
    CHECK (
        (state = 'leased' AND lease_owner IS NOT NULL AND lease_token IS NOT NULL AND lease_expires_at IS NOT NULL)
        OR
        (state <> 'leased' AND lease_owner IS NULL AND lease_token IS NULL AND lease_expires_at IS NULL)
    ),
    CHECK (
        (state IN ('done', 'dead') AND completed_at IS NOT NULL)
        OR
        (state IN ('ready', 'leased') AND completed_at IS NULL)
    ),
    CHECK (dispatched_at IS NULL OR state IN ('leased', 'done', 'dead'))
);

CREATE INDEX job_tasks_claim_idx
    ON job_tasks (priority DESC, available_at, id)
    WHERE state = 'ready';
CREATE INDEX job_tasks_expired_lease_idx
    ON job_tasks (lease_expires_at, id)
    WHERE state = 'leased';
CREATE INDEX job_tasks_job_idx ON job_tasks (tenant_id, job_id, created_at, id);
