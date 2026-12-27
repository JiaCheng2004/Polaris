-- Provider file materialization is a cross-system saga. A durable, fenced
-- claim serializes uploads for one immutable file/provider namespace across
-- gateway replicas and prevents file metadata from being finalized while an
-- upstream upload is in flight. The completion transaction either publishes
-- the claimant as the sole authoritative handle or records its exact provider
-- authority and file id as a crash-retryable cleanup task.
CREATE TABLE file_provider_materialization_claims (
    polaris_id                TEXT NOT NULL,
    provider_namespace       TEXT NOT NULL,
    claim_id                  TEXT NOT NULL UNIQUE,
    provider                  TEXT NOT NULL,
    provider_cleanup_scope    TEXT NOT NULL,
    model_id                  TEXT NOT NULL,
    operation                 TEXT NOT NULL,
    purpose                   TEXT NOT NULL,
    lease_expires_at          TIMESTAMPTZ NOT NULL,
    created_at                TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (polaris_id, provider_namespace),
    CONSTRAINT file_provider_materialization_claims_file_fk
        FOREIGN KEY (polaris_id) REFERENCES files (polaris_id) ON DELETE RESTRICT,
    CHECK (claim_id <> ''),
    CHECK (provider_namespace <> ''),
    CHECK (provider <> ''),
    CHECK (provider_cleanup_scope <> ''),
    CHECK (model_id <> ''),
    CHECK (operation <> ''),
    CHECK (purpose IN ('user_data', 'vision', 'assistants')),
    CHECK (lease_expires_at > created_at)
);

CREATE INDEX file_provider_materialization_claims_lease_idx
    ON file_provider_materialization_claims
       (lease_expires_at, polaris_id, provider_namespace);
