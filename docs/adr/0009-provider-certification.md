# 0009: Certify provider operations, not provider names

- Status: accepted

## Context

A provider may support chat but not tool streaming, image edits but not URL
inputs, or different capabilities by region and API version. A boolean provider
or modality claim overstates compatibility and becomes stale quickly.

## Decision

Each adapter publishes operation manifests covering accepted items, emitted
events, limits, auth, API version, retry/idempotency behavior, evidence date,
and tier. Stable routing requires a certified manifest for all requested
features. Preview and experimental operations are visibly gated.

## Consequences

Provider breadth grows more slowly but claims become auditable. Live smoke tests
remain credential-gated and update evidence rather than making CI depend on
third-party availability.
