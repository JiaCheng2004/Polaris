-- Durable capability claims for realtime audio and streaming transcription.
-- The signed client capability remains self-contained, but its high-entropy
-- JTI is claimed here before any provider connection. No plaintext capability
-- or provider credential is persisted.

CREATE TABLE realtime_session_claims (
    jti                      TEXT PRIMARY KEY CHECK (jti ~ '^[a-f0-9]{48}$'),
    kind                     TEXT NOT NULL CHECK (kind IN ('realtime_audio', 'streaming_transcription')),
    organization_id          UUID NOT NULL,
    project_id               UUID NOT NULL,
    principal_id             UUID NOT NULL,
    credential_id            TEXT NOT NULL,
    provider                 TEXT NOT NULL CHECK (length(provider) BETWEEN 1 AND 128),
    model                    TEXT NOT NULL CHECK (length(model) BETWEEN 1 AND 512),
    state                    TEXT NOT NULL DEFAULT 'issued'
        CHECK (state IN ('issued', 'active', 'completed', 'failed', 'expired')),
    budget_reservation_id    UUID,
    budget_reservation_nanos BIGINT NOT NULL DEFAULT 0 CHECK (budget_reservation_nanos >= 0),
    fencing_token            UUID,
    terminal_action          TEXT CHECK (terminal_action IN ('released', 'settled')),
    actual_nanos             BIGINT CHECK (actual_nanos >= 0),
    created_at               TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at               TIMESTAMPTZ NOT NULL,
    activated_at             TIMESTAMPTZ,
    terminal_at              TIMESTAMPTZ,
    version                  BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    CONSTRAINT realtime_session_claims_membership_fk
        FOREIGN KEY (organization_id, project_id, principal_id)
        REFERENCES project_memberships (organization_id, project_id, principal_id) ON DELETE RESTRICT,
    CONSTRAINT realtime_session_claims_credential_fk
        FOREIGN KEY (credential_id)
        REFERENCES api_key_credentials (id) ON DELETE RESTRICT,
    CONSTRAINT realtime_session_claims_budget_fk
        FOREIGN KEY (project_id, budget_reservation_id)
        REFERENCES hard_budget_reservations (project_id, id) ON DELETE RESTRICT,
    CHECK (expires_at > created_at),
    CHECK ((budget_reservation_id IS NULL AND budget_reservation_nanos = 0)
        OR (budget_reservation_id IS NOT NULL AND budget_reservation_nanos > 0)),
    CHECK ((state = 'issued' AND fencing_token IS NULL AND activated_at IS NULL
            AND terminal_action IS NULL AND actual_nanos IS NULL AND terminal_at IS NULL)
        OR (state = 'active' AND fencing_token IS NOT NULL AND activated_at IS NOT NULL
            AND terminal_action IS NULL AND actual_nanos IS NULL AND terminal_at IS NULL)
        OR (state IN ('completed', 'failed', 'expired') AND terminal_action IS NOT NULL
            AND terminal_at IS NOT NULL
            AND ((terminal_action = 'released' AND actual_nanos IS NULL)
                OR (terminal_action = 'settled' AND actual_nanos IS NOT NULL))))
);

CREATE UNIQUE INDEX realtime_session_claims_fencing_unique
    ON realtime_session_claims (fencing_token) WHERE fencing_token IS NOT NULL;
CREATE INDEX realtime_session_claims_project_created_idx
    ON realtime_session_claims (project_id, created_at DESC, jti);
CREATE INDEX realtime_session_claims_expiry_idx
    ON realtime_session_claims (expires_at, jti) WHERE state IN ('issued', 'active');
CREATE INDEX realtime_session_claims_budget_idx
    ON realtime_session_claims (project_id, budget_reservation_id)
    WHERE budget_reservation_id IS NOT NULL;

-- Audit pagination uses a stable (created_at, id) cursor. Request IDs join an
-- administrative event back to the originating API trace without relying on
-- metadata_json conventions.
ALTER TABLE audit_events
    ADD COLUMN request_id TEXT NOT NULL DEFAULT '';
DROP INDEX audit_events_project_created_idx;
CREATE INDEX audit_events_project_created_idx
    ON audit_events (project_id, created_at DESC, id DESC);
