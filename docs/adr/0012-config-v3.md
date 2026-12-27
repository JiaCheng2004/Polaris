# 0012: Adopt strict configuration version 3

- Status: accepted

## Context

Configuration v2 exposed removed modalities and mixed evaluation defaults with
production-capable settings. Pre-1.0 is the right time to reject stale input
rather than carry ambiguous aliases.

## Decision

Configuration v3 is strict by default, has deterministic imports, rejects v2,
and represents only current runtime features. JSON Schema is canonical; examples
and loader tests must remain in lockstep. Reload operates on validated immutable
snapshots and rejects changes to non-reloadable roots.

## Consequences

Existing v2 users must migrate explicitly. Errors identify complete field paths
and CI rejects schema/example drift. Future breaking config changes increment
the version instead of silently changing meaning.
