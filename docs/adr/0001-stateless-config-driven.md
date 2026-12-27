# 0001: Stateless, config-driven gateway

- Status: superseded by [0007](./0007-postgres-authority.md) and
  [0011](./0011-production-topology.md)

> [!WARNING]
> This decision is no longer in force. The record stays to explain how Polaris got here.

The original decision described the whole gateway as stateless and treated
SQLite, PostgreSQL, and memory-backed components as interchangeable. That model
is insufficient for multi-replica idempotency, hard budgets, durable jobs,
identity, and audit guarantees.

The retained idea is narrower: synchronous request execution is horizontally
scalable and configuration snapshots are immutable. PostgreSQL is now required
for production correctness, with Valkey used only for acceleration.
