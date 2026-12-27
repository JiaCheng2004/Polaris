# Repository Guidelines

## Authority and product boundaries

Polaris is a pre-1.0, self-hosted AI gateway written in Go. The tracked
documents are authoritative in this order:

1. `spec/openapi/polaris.v1.yaml` and `spec/asyncapi/polaris.v1.yaml` define the
   public HTTP and streaming contracts.
2. `schema/polaris.config.schema.json` defines accepted configuration.
3. `docs/ARCHITECTURE.md` defines component boundaries and runtime invariants.
4. Accepted records in `docs/adr/` explain durable architectural decisions.
5. `docs/PRODUCT_SCOPE.md` defines stable, preview, and excluded capabilities.

The former root blueprint and phase documents were retired because they mixed
aspirational designs with implemented behavior. Do not recreate a competing
source of truth. When code and a contract disagree, either fix the code or
change the contract and its tests in the same change.

## Repository layout

- `cmd/polaris/`: process entrypoint and lifecycle wiring only.
- `internal/protocol/v1/`: lossless canonical interaction and event contracts.
- `internal/gateway/`: HTTP/WebSocket adapters, middleware, and composition.
- `internal/provider/<name>/`: isolated upstream adapters.
- `internal/files/`: verified provider materialization and durable external-
  artifact cleanup orchestration.
- `internal/durable/`: PostgreSQL repositories and migrations for production
  identity, admission, idempotency, job state, atomic control-plane audit, and
  single-claim realtime sessions.
- `internal/store/postgres/`: runtime request, file, usage, and audit storage.
- `internal/store/cache/`: optional Valkey-compatible acceleration; never the
  sole owner of correctness-critical state.
- `internal/store/blob/`: S3-compatible production objects and local-dev disk.
- `internal/config/`: strict, versioned configuration loading and validation.
- `pkg/client/`: independently usable public Go client.
- `sdk/typescript/`: TypeScript client, released with the version of the gateway.
- `web/console/`: optional administrative console.
- `tests/`: contract, integration, end-to-end, migration, and failure tests.
- `docs/`: user, operator, contributor, security, and decision documentation.
- `scripts/ci/`: what the Makefile and the workflows run; `scripts/release/`: the
  steps of `release.yml`; `scripts/tool.sh`: the versions of the Go tools.

Keep dependency direction inward: transport and providers depend on canonical
protocol types; the canonical protocol does not depend on Gin, storage, or a
provider SDK. Providers never import gateway packages. Gateway composition uses
an opaque production/evaluation persistence bundle and injects consumer-owned
role interfaces; do not restore a handler-visible monolithic store. Cache
failures must not corrupt durable state. PostgreSQL transactions own identity,
admission, budgets, idempotency, job transitions, control-plane audit, and
realtime session claims. Do not add speculative messaging infrastructure
without a shipped producer, consumer, and operator contract.

## Stable scope

The stable scope of v0.1 is `/v1/interactions`, embeddings, files, image
generation and edits, video jobs, speech synthesis, transcription, WebSocket
realtime, discovery, and the project-scoped production control plane.
`/v1/responses`, `/v1/chat/completions`, and `/v1/messages` are deprecated
compatibility projections. A projection must reject unrepresentable input with
a machine-readable loss report; it must never silently discard semantics.

Gateway-managed tools, MCP, semantic caching, remote guardrails, and providers
without current certification evidence are preview or experimental. Tools and
MCP are evaluation-only in v0.1 because their mutable configuration is not yet
project-scoped in PostgreSQL.

Music, podcast generation, meeting notes, interpreting, specialized
translation, provider batch passthrough, managed voice lifecycle, and local
document-understanding pipelines are outside the stable product. Experimental
providers and features must be clearly gated and must not appear certified.

## Development commands

- `make verify` runs the complete local release gate.
- `make test` runs uncached `go test -count=1 -race ./...`.
- `make check` runs all checks that start no server.
- `make lint` runs repository linters.
- `make contracts` validates OpenAPI, AsyncAPI, configuration, and SDK drift.
- `make integration` runs PostgreSQL, Valkey, and S3 integration tests.
- `make build` builds the static `polaris` binary.
- `make build-console` builds the optional console.
- `make compose-up` starts the supported local stack.

Use the exact Go, Node, and Python versions declared by `go.mod`,
`.tool-versions`, and package `engines`. Prefer `rg` for repository search.
Format Go with `make fmt` and keep exported APIs documented.

## Implementation rules

- Prefer small, explicit interfaces owned by the consumer. Avoid generic
  repositories, ORMs, global registries, and hidden service locators.
- Use integer nano-USD for monetary values. Never use floating point for budget
  admission or persisted cost.
- Use PostgreSQL leased work with fencing tokens and `FOR UPDATE SKIP LOCKED`.
  `LISTEN/NOTIFY` may reduce polling latency but is never the source of truth.
- Add asynchronous messaging only with a real producer, idempotent consumer,
  operator surface, failure-recovery tests, and an accepted ADR that defines
  its transactional boundary and delivery semantics.
- Scope every mutable record and cache key by project. Authorization checks use
  the authenticated principal and never trust caller-supplied ownership fields.
- Tombstone files durably before external deletion; expiry uses the same
  crash-retryable cleanup state. Provider-file handle reuse must include an
  opaque deployment/credential-revision, model, operation, and purpose scope.
- Rotate provider connections with the documented two-sided restart protocol.
  Retained revisions are continuation-only, time-bounded, and exact-model
  scoped; retained Google Vertex revisions require an immutable explicit
  credential file rather than ambient ADC.
- Store high-entropy API keys as versioned, salted keyed hashes with a rotatable
  server-side pepper; display a non-secret prefix only. Provider credentials
  are resolved from environment or external secret references and are never
  logged.
- Production dependency transports use authenticated, certificate-verifying
  TLS. Plaintext PostgreSQL, Valkey, S3, URL ingestion, and OTLP are confined to
  explicitly named local test fixtures; never broaden the dangerous fixture
  override into a deployment default.
- Enforce request-size limits and reject non-identity `Content-Encoding` before
  body reads; enforce URL-fetch, redirect, media-type, and egress limits before
  allocation or provider calls.
- Keep exact caching deterministic and namespace it by tenant, authorization,
  output policy, routing, safe provider configuration, and protocol revision.
  Semantic caching remains experimental and disabled by default.
- Timeouts, retries, circuit breaking, and hedging must share one attempt budget.
  Do not retry non-replayable requests or hedge side-effecting operations.
- Emit structured errors with stable codes, request IDs, and retry metadata.
  Streams use typed events, monotonic sequence numbers, terminal usage, and a
  single terminal state.
- In production, keep readiness and metrics on the distinct private operations
  listener; only liveness belongs on the public API listener.
- Tests never call live providers unless they are in the credential-gated smoke
  workflow. Adapter tests use `httptest.Server` and cover malformed upstream
  payloads, cancellation, limits, and error mapping.

## Contract and documentation discipline

Any public route change updates OpenAPI, AsyncAPI when applicable, human API
documentation, both SDKs, compatibility fixtures, and changelog in one change.
Any config change updates JSON Schema, examples, configuration docs, and strict
loader tests. Provider capability claims require a certification manifest and
credential-gated evidence date.

Avoid comments that restate code. Preserve comments that explain security,
concurrency, wire-compatibility, or data-integrity invariants. Scan for stale
TODOs, dead files, generated drift, broken links, and secret material before
release.

## Commits and pull requests

Use imperative conventional commits such as `gateway: enforce projection loss
checks`. Keep changes reviewable, explain architectural and migration impact,
and include test evidence. Never add assistant or tool-vendor attribution,
generated-by footers, vendor noreply identities, or similar markers to commits,
pull requests, or repository files.
