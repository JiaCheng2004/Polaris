-- Bound production control-plane collections and replay material. Application
-- transactions enforce the per-project active-resource quotas; these checks
-- ensure individual rows cannot bypass the public contract.

ALTER TABLE project_memberships
    ADD CONSTRAINT project_memberships_roles_count_check
        CHECK (cardinality(roles) <= 32 AND array_position(roles, NULL) IS NULL);

ALTER TABLE api_key_credentials
    ADD CONSTRAINT api_key_credentials_roles_count_check
        CHECK (cardinality(roles) <= 32 AND array_position(roles, NULL) IS NULL),
    ADD CONSTRAINT api_key_credentials_actions_count_check
        CHECK (cardinality(actions) <= 32 AND array_position(actions, NULL) IS NULL);

ALTER TABLE audit_events
    ADD CONSTRAINT audit_events_id_length_check
        CHECK (length(id) BETWEEN 1 AND 128),
    ADD CONSTRAINT audit_events_request_id_length_check
        CHECK (request_id IS NULL OR length(request_id) <= 256),
    ADD CONSTRAINT audit_events_actor_key_id_length_check
        CHECK (actor_key_id IS NULL OR length(actor_key_id) <= 128),
    ADD CONSTRAINT audit_events_kind_length_check
        CHECK (length(kind) BETWEEN 1 AND 128),
    ADD CONSTRAINT audit_events_resource_type_length_check
        CHECK (length(resource_type) BETWEEN 1 AND 128),
    ADD CONSTRAINT audit_events_resource_id_length_check
        CHECK (length(resource_id) BETWEEN 1 AND 256),
    ADD CONSTRAINT audit_events_metadata_size_check
        CHECK (octet_length(metadata_json::text) <= 8192);

ALTER TABLE request_logs
    ADD CONSTRAINT request_logs_id_length_check
        CHECK (length(id) BETWEEN 1 AND 128),
    ADD CONSTRAINT request_logs_request_id_length_check
        CHECK (length(request_id) BETWEEN 1 AND 256),
    ADD CONSTRAINT request_logs_key_id_length_check
        CHECK (length(key_id) BETWEEN 1 AND 128),
    ADD CONSTRAINT request_logs_model_length_check
        CHECK (length(model) BETWEEN 1 AND 512),
    ADD CONSTRAINT request_logs_modality_length_check
        CHECK (length(modality) BETWEEN 1 AND 64),
    ADD CONSTRAINT request_logs_interface_family_length_check
        CHECK (interface_family IS NULL OR length(interface_family) BETWEEN 1 AND 64),
    ADD CONSTRAINT request_logs_token_source_length_check
        CHECK (token_source IS NULL OR length(token_source) BETWEEN 1 AND 64),
    ADD CONSTRAINT request_logs_cache_status_length_check
        CHECK (cache_status IS NULL OR length(cache_status) BETWEEN 1 AND 64),
    ADD CONSTRAINT request_logs_fallback_model_length_check
        CHECK (fallback_model IS NULL OR length(fallback_model) BETWEEN 1 AND 512),
    ADD CONSTRAINT request_logs_trace_id_length_check
        CHECK (trace_id IS NULL OR length(trace_id) BETWEEN 1 AND 128),
    ADD CONSTRAINT request_logs_toolset_length_check
        CHECK (toolset IS NULL OR length(toolset) BETWEEN 1 AND 256),
    ADD CONSTRAINT request_logs_mcp_binding_length_check
        CHECK (mcp_binding IS NULL OR length(mcp_binding) BETWEEN 1 AND 256),
    ADD CONSTRAINT request_logs_cost_source_length_check
        CHECK (cost_source IS NULL OR length(cost_source) BETWEEN 1 AND 64),
    ADD CONSTRAINT request_logs_error_type_length_check
        CHECK (error_type IS NULL OR length(error_type) BETWEEN 1 AND 256);

ALTER TABLE idempotency_records
    ADD COLUMN response_body_encoding TEXT,
    ADD COLUMN response_body_key_id TEXT,
    ADD COLUMN response_body_nonce BYTEA,
    ADD CONSTRAINT idempotency_records_response_headers_size_check
        CHECK (response_headers IS NULL OR octet_length(response_headers::text) <= 8192),
    DROP CONSTRAINT idempotency_records_response_body_check,
    ADD CONSTRAINT idempotency_records_response_body_check
        CHECK (response_body IS NULL OR octet_length(response_body) <= 65552),
    ADD CONSTRAINT idempotency_records_response_protection_check CHECK (
        (response_body_encoding IS NULL AND response_body_key_id IS NULL AND response_body_nonce IS NULL)
        OR
        (response_body_encoding = 'aes-256-gcm-v1'
            AND length(response_body_key_id) BETWEEN 1 AND 128
            AND octet_length(response_body_nonce) = 12
            AND response_body IS NOT NULL)
    );

DROP INDEX api_key_credentials_project_idx;
CREATE INDEX api_key_credentials_project_idx
    ON api_key_credentials (project_id, created_at DESC, id DESC);

CREATE INDEX project_memberships_service_accounts_page_idx
    ON project_memberships (project_id, created_at DESC, principal_id DESC);
