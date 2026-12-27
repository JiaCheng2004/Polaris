CREATE TABLE organizations (
    id          UUID PRIMARY KEY,
    slug        TEXT NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    name        TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    state       TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'archived')),
    version     BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    archived_at TIMESTAMPTZ,
    CHECK ((state = 'active' AND archived_at IS NULL) OR (state = 'archived' AND archived_at IS NOT NULL))
);

CREATE TABLE projects (
    id              UUID PRIMARY KEY,
    organization_id UUID NOT NULL REFERENCES organizations (id) ON DELETE RESTRICT,
    slug            TEXT NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    name            TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    state           TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'archived')),
    version         BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    archived_at     TIMESTAMPTZ,
    UNIQUE (organization_id, id),
    UNIQUE (organization_id, slug),
    CHECK ((state = 'active' AND archived_at IS NULL) OR (state = 'archived' AND archived_at IS NOT NULL))
);

CREATE TABLE principals (
    id               UUID PRIMARY KEY,
    organization_id  UUID NOT NULL REFERENCES organizations (id) ON DELETE RESTRICT,
    kind             TEXT NOT NULL CHECK (kind IN ('user', 'service_account')),
    display_name     TEXT NOT NULL CHECK (length(display_name) BETWEEN 1 AND 200),
    external_subject TEXT,
    state            TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'disabled')),
    version          BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    disabled_at      TIMESTAMPTZ,
    UNIQUE (organization_id, id),
    CHECK (external_subject IS NULL OR length(external_subject) BETWEEN 1 AND 512),
    CHECK ((state = 'active' AND disabled_at IS NULL) OR (state = 'disabled' AND disabled_at IS NOT NULL))
);

CREATE UNIQUE INDEX principals_external_subject_unique
    ON principals (organization_id, external_subject)
    WHERE external_subject IS NOT NULL;

CREATE TABLE project_memberships (
    organization_id UUID NOT NULL,
    project_id      UUID NOT NULL,
    principal_id    UUID NOT NULL,
    roles           TEXT[] NOT NULL DEFAULT '{}'::text[],
    state           TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'revoked')),
    version         BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    revoked_at      TIMESTAMPTZ,
    PRIMARY KEY (project_id, principal_id),
    UNIQUE (organization_id, project_id, principal_id),
    CONSTRAINT project_memberships_project_fk FOREIGN KEY (organization_id, project_id)
        REFERENCES projects (organization_id, id) ON DELETE RESTRICT,
    CONSTRAINT project_memberships_principal_fk FOREIGN KEY (organization_id, principal_id)
        REFERENCES principals (organization_id, id) ON DELETE RESTRICT,
    CHECK ((state = 'active' AND revoked_at IS NULL) OR (state = 'revoked' AND revoked_at IS NOT NULL))
);

CREATE TABLE project_membership_actions (
    organization_id UUID NOT NULL,
    project_id      UUID NOT NULL,
    principal_id    UUID NOT NULL,
    action          TEXT NOT NULL CHECK (length(action) BETWEEN 1 AND 128),
    granted_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    revoked_at      TIMESTAMPTZ,
    PRIMARY KEY (project_id, principal_id, action),
    CONSTRAINT project_membership_actions_membership_fk
        FOREIGN KEY (organization_id, project_id, principal_id)
        REFERENCES project_memberships (organization_id, project_id, principal_id) ON DELETE RESTRICT
);

CREATE INDEX project_membership_actions_active_idx
    ON project_membership_actions (project_id, principal_id, action)
    WHERE revoked_at IS NULL;

CREATE TABLE api_key_credentials (
    id              TEXT PRIMARY KEY CHECK (id ~ '^[a-z2-7]{16}$'),
    organization_id UUID NOT NULL,
    project_id      UUID NOT NULL,
    principal_id    UUID NOT NULL,
    name            TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    key_prefix      TEXT NOT NULL UNIQUE CHECK (length(key_prefix) BETWEEN 1 AND 128),
    secret_hash     TEXT NOT NULL CHECK (length(secret_hash) BETWEEN 32 AND 1024),
    roles           TEXT[] NOT NULL DEFAULT '{}'::text[],
    actions         TEXT[] NOT NULL DEFAULT '{}'::text[],
    created_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at      TIMESTAMPTZ,
    revoked_at      TIMESTAMPTZ,
    last_used_at    TIMESTAMPTZ,
    version         BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    CONSTRAINT api_key_credentials_membership_fk
        FOREIGN KEY (organization_id, project_id, principal_id)
        REFERENCES project_memberships (organization_id, project_id, principal_id) ON DELETE RESTRICT,
    CHECK (expires_at IS NULL OR expires_at > created_at)
);

CREATE INDEX api_key_credentials_project_idx ON api_key_credentials (project_id, created_at DESC, id);
CREATE INDEX api_key_credentials_principal_idx ON api_key_credentials (principal_id, created_at DESC, id);

CREATE TABLE hard_budget_policies (
    id              UUID PRIMARY KEY,
    organization_id UUID NOT NULL,
    project_id      UUID NOT NULL,
    name            TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    limit_nanos     BIGINT NOT NULL CHECK (limit_nanos > 0),
    window_kind     TEXT NOT NULL CHECK (window_kind IN ('daily', 'monthly', 'lifetime')),
    state           TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'archived')),
    version         BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    archived_at     TIMESTAMPTZ,
    UNIQUE (project_id, id),
    CONSTRAINT hard_budget_policies_project_fk FOREIGN KEY (organization_id, project_id)
        REFERENCES projects (organization_id, id) ON DELETE RESTRICT,
    CHECK ((state = 'active' AND archived_at IS NULL) OR (state = 'archived' AND archived_at IS NOT NULL))
);

CREATE INDEX hard_budget_policies_project_idx
    ON hard_budget_policies (project_id, state, id);

CREATE TABLE hard_budget_windows (
    project_id      UUID NOT NULL,
    budget_id       UUID NOT NULL,
    window_start    TIMESTAMPTZ NOT NULL,
    window_end      TIMESTAMPTZ NOT NULL,
    limit_nanos     BIGINT NOT NULL CHECK (limit_nanos > 0),
    spent_nanos     BIGINT NOT NULL DEFAULT 0 CHECK (spent_nanos >= 0),
    reserved_nanos  BIGINT NOT NULL DEFAULT 0 CHECK (reserved_nanos >= 0),
    version         BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    PRIMARY KEY (budget_id, window_start),
    UNIQUE (project_id, budget_id, window_start),
    CONSTRAINT hard_budget_windows_policy_fk FOREIGN KEY (project_id, budget_id)
        REFERENCES hard_budget_policies (project_id, id) ON DELETE RESTRICT,
    CHECK (window_end > window_start),
    CHECK (reserved_nanos <= limit_nanos),
    CHECK (spent_nanos <= limit_nanos - reserved_nanos)
);

CREATE TABLE hard_budget_reservations (
    id              UUID PRIMARY KEY,
    organization_id UUID NOT NULL,
    project_id      UUID NOT NULL,
    operation_id    TEXT NOT NULL CHECK (length(operation_id) BETWEEN 1 AND 256),
    input_hash      BYTEA NOT NULL CHECK (octet_length(input_hash) = 32),
    state           TEXT NOT NULL CHECK (state IN ('held', 'settled', 'released')),
    requested_nanos BIGINT NOT NULL CHECK (requested_nanos > 0),
    actual_nanos    BIGINT CHECK (actual_nanos >= 0),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at      TIMESTAMPTZ NOT NULL,
    settled_at      TIMESTAMPTZ,
    released_at     TIMESTAMPTZ,
    version         BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    UNIQUE (project_id, id),
    UNIQUE (project_id, operation_id),
    CONSTRAINT hard_budget_reservations_project_fk FOREIGN KEY (organization_id, project_id)
        REFERENCES projects (organization_id, id) ON DELETE RESTRICT,
    CHECK (expires_at > created_at),
    CHECK (
        (state = 'held' AND actual_nanos IS NULL AND settled_at IS NULL AND released_at IS NULL)
        OR (state = 'settled' AND actual_nanos IS NOT NULL AND settled_at IS NOT NULL AND released_at IS NULL)
        OR (state = 'released' AND actual_nanos IS NULL AND settled_at IS NULL AND released_at IS NOT NULL)
    )
);

CREATE INDEX hard_budget_reservations_expiry_idx
    ON hard_budget_reservations (expires_at, id)
    WHERE state = 'held';

CREATE TABLE hard_budget_reservation_lines (
    project_id      UUID NOT NULL,
    reservation_id UUID NOT NULL,
    budget_id       UUID NOT NULL,
    window_start    TIMESTAMPTZ NOT NULL,
    reserved_nanos  BIGINT NOT NULL CHECK (reserved_nanos > 0),
    settled_nanos   BIGINT CHECK (settled_nanos >= 0 AND settled_nanos <= reserved_nanos),
    PRIMARY KEY (reservation_id, budget_id),
    CONSTRAINT hard_budget_reservation_lines_reservation_fk
        FOREIGN KEY (project_id, reservation_id)
        REFERENCES hard_budget_reservations (project_id, id) ON DELETE RESTRICT,
    CONSTRAINT hard_budget_reservation_lines_window_fk
        FOREIGN KEY (project_id, budget_id, window_start)
        REFERENCES hard_budget_windows (project_id, budget_id, window_start) ON DELETE RESTRICT
);

CREATE INDEX hard_budget_reservation_lines_window_idx
    ON hard_budget_reservation_lines (project_id, budget_id, window_start, reservation_id);

CREATE TABLE idempotency_records (
    id               UUID PRIMARY KEY,
    project_id       UUID NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    operation        TEXT NOT NULL CHECK (length(operation) BETWEEN 1 AND 256),
    key_hash         BYTEA NOT NULL CHECK (octet_length(key_hash) = 32),
    input_hash       BYTEA NOT NULL CHECK (octet_length(input_hash) = 32),
    state            TEXT NOT NULL CHECK (state IN ('claimed', 'completed', 'indeterminate')),
    claim_token      TEXT,
    lease_expires_at TIMESTAMPTZ,
    dispatched_at    TIMESTAMPTZ,
    response_status  INTEGER CHECK (response_status BETWEEN 100 AND 599),
    response_headers JSONB,
    response_body    BYTEA,
    error_code       TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    completed_at     TIMESTAMPTZ,
    expires_at       TIMESTAMPTZ NOT NULL,
    version          BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    UNIQUE (project_id, operation, key_hash),
    CHECK (expires_at > created_at),
    CHECK (response_headers IS NULL OR jsonb_typeof(response_headers) = 'object'),
    CHECK (response_body IS NULL OR octet_length(response_body) <= 65536),
    CHECK (error_code IS NULL OR length(error_code) BETWEEN 1 AND 256),
    CHECK (
        (state = 'claimed' AND claim_token IS NOT NULL AND lease_expires_at IS NOT NULL
            AND response_status IS NULL AND response_headers IS NULL AND response_body IS NULL
            AND completed_at IS NULL)
        OR (state = 'completed' AND claim_token IS NULL AND lease_expires_at IS NULL
            AND response_status IS NOT NULL AND response_headers IS NOT NULL AND completed_at IS NOT NULL)
        OR (state = 'indeterminate' AND claim_token IS NULL AND lease_expires_at IS NULL
            AND response_status IS NULL AND response_headers IS NULL AND response_body IS NULL
            AND completed_at IS NOT NULL)
    )
);

CREATE INDEX idempotency_records_expiry_idx ON idempotency_records (expires_at, id);
CREATE INDEX idempotency_records_claim_lease_idx
    ON idempotency_records (lease_expires_at, id)
    WHERE state = 'claimed';

ALTER TABLE jobs
    ADD CONSTRAINT jobs_project_fk FOREIGN KEY (tenant_id) REFERENCES projects (id) ON DELETE RESTRICT;
