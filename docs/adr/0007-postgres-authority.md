# 0007: PostgreSQL is the production authority and durable-work substrate

- Status: accepted

## Context

Process-local coordinators, caches, and best-effort usage writers cannot provide
cross-replica idempotency, strict budgets, durable async work, or reliable audit
history. Introducing a separate queue would add consistency and operational
cost before measured throughput requires it.

## Decision

PostgreSQL owns correctness-critical state. Durable-work consumers claim rows with
`FOR UPDATE SKIP LOCKED`, leases, and fencing tokens. `LISTEN/NOTIFY` may be an
optional latency hint but is never authority. Valkey is acceleration only;
S3-compatible storage owns large file payloads. SQLite is an evaluation
profile, not a production substitute.

The v0.1 runtime uses PostgreSQL for identity, hard budgets, video idempotency/
job correlation, files, usage, audit, and replica-safe realtime session claims.
Security-sensitive project-control mutations insert their audit record in the
same transaction. Realtime/live-transcription activation atomically claims a
non-secret capability identity and fences the terminal budget transition. It
also tombstones files before external deletion and persists leased cleanup tasks
for object/provider artifacts. It ships lease/fencing repository primitives,
but no separate worker.

## Consequences

Production requires PostgreSQL and migrations. Wired state transitions are
recoverable from one authority and fencing protects repository consumers from
stale leases. A separately shipped worker or messaging system requires an
implemented end-to-end consumer, failure evidence, and a new ADR.
