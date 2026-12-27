# 0006: Canonical interactions and explicit compatibility projections

- Status: accepted

## Context

No provider wire format can represent every other provider without loss. Chat
messages in particular cannot faithfully carry ordered multimodal items,
reasoning continuity, provider signatures, refusals, and evolving tool events.

## Decision

Polaris owns a versioned, provider-neutral interaction and typed event model.
`/v1/interactions` is canonical. Responses, Chat Completions, and Messages are
boundary projections with machine-readable loss analysis. Semantic loss is
rejected before dispatch; explicitly permitted metadata loss is observable.
The stream reducer must reproduce the unary response deterministically.

## Alternatives

- Provider-native passthrough prevents unified policy and routing.
- Chat Completions as the internal model is familiar but structurally lossy.
- A generic untyped JSON envelope defers correctness to runtime conventions.

## Consequences

Adapters implement more deliberate translation and fixtures. The canonical
model can evolve independently from provider marketing APIs, and applications
can opt into the full-fidelity surface without losing familiar compatibility
endpoints.
