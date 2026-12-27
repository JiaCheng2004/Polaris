-- Bind newly issued durable realtime claims to the same opaque provider
-- deployment revision carried by their signed capability. Existing rows remain
-- nullable for the short pre-migration session window; their signed token is
-- still exact and they age out under the existing expiry fence.

ALTER TABLE realtime_session_claims
    ADD COLUMN provider_revision TEXT;

ALTER TABLE realtime_session_claims
    ADD CONSTRAINT realtime_session_claims_provider_revision_check
    CHECK (provider_revision IS NULL OR length(provider_revision) BETWEEN 1 AND 64);
