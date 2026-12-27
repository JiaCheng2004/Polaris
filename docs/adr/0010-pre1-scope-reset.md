# 0010: Reset the pre-1.0 product scope

- Status: accepted

## Context

The repository accumulated music, podcasts, notes, interpreting, translation,
managed voices, batch passthrough, and local understanding before the shared
identity and durability substrate was production-ready. Carrying these APIs
would make accidental contracts permanent.

## Decision

Remove those surfaces before the first release. Focus stable support on
interactions and compatibility projections, embeddings, files, images, video,
TTS/STT, WebSocket realtime, discovery, and project administration. Keep tools,
MCP, semantic caching, remote/LLM guardrails, adaptive routing, and uncertified
providers behind explicit preview/experimental gates. Tools and MCP remain
evaluation-only until their state is project-scoped in PostgreSQL.

## Consequences

This is intentionally breaking because there is no published stable release.
The repository is smaller, documentation can be accurate, and engineering
effort targets cross-cutting correctness rather than modality count.
