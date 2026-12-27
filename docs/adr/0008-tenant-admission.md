# 0008: Unify tenancy, admission, budget, and idempotency

- Status: accepted

## Context

Separate static, virtual-key, and external-auth paths produced different tenant
semantics. Retrospective spend checks race, and process-local idempotency cannot
coordinate replicas.

## Decision

Organizations contain projects; the v0.1 production path provisions service
accounts as principals and API keys as credentials. Authorization is always
project-scoped. Admission atomically reserves conservative nano-USD capacity in
PostgreSQL. Durable video idempotency binds project, endpoint, key, and request
hash. General `/v1` OIDC, request-count budgets, and token-count budgets require
their own implemented contract before being claimed.

## Consequences

Every caller-owned data and cache design includes project scope. Billable
project-mode operations incur a database transaction before provider dispatch;
video submission also incurs a durable idempotency transaction. Realtime and
live-transcription bootstrap reservations are coupled to a single-claim session
record so replay or crash recovery cannot release spend after provider work may
have begun. Evaluation mode may relax durability only when it is unmistakably
marked non-production.
