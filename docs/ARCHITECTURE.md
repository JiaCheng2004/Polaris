# Architecture

This document describes how Polaris is built and which rules its parts keep. The public
API is defined by the
[OpenAPI](https://github.com/JiaCheng2004/Polaris/blob/main/spec/openapi/polaris.v1.yaml)
and [AsyncAPI](https://github.com/JiaCheng2004/Polaris/blob/main/spec/asyncapi/polaris.v1.yaml)
documents, the configuration by its
[JSON Schema](https://github.com/JiaCheng2004/Polaris/blob/main/schema/polaris.config.schema.json).
The [decision records](./adr/README.md) say why things are as they are.

## What Polaris is

Polaris stands between applications and AI providers. It authenticates the caller, checks
the request against the contract and the policies of the project, reserves the money that
it may cost, calls a model, and records what happened. It keeps no prompts, conversations
or documents, and it is not an agent framework. [Product Scope](./PRODUCT_SCOPE.md) lists
what is stable, what is a preview, and what is left out.

It runs in one of two ways:

| | Production | Evaluation |
| --- | --- | --- |
| Settings | `deployment.profile: production`, `auth.mode: project` | every other `auth.mode` |
| Purpose | any number of gateways that share one PostgreSQL | one process, to try things out |
| Identity and money | projects, service accounts, hard budgets | keys, policies and budgets of a simpler control plane |
| Storage | PostgreSQL, Valkey and S3, all over TLS | SQLite or PostgreSQL; memory or Valkey; disk or S3 |
| Tools, MCP, semantic cache | refused | available as previews |

Unless it says otherwise, this document is about production.

## The system

```mermaid
flowchart LR
    apps["Applications"] -- "HTTP, SSE,<br/>WebSocket" --> gateway
    admins["Administrators"] -- "/v1 or the<br/>console" --> gateway
    operators["Operators"] -- "private listener:<br/>readiness, metrics" --> gateway
    gateway["Gateways,<br/>one or more"] --> providers["AI providers"]
    gateway --> postgres[("PostgreSQL<br/>everything that<br/>has to be right")]
    gateway --> valkey[("Valkey<br/>rate limits,<br/>response cache")]
    gateway --> s3[("S3<br/>contents<br/>of files")]
```

All gateways of a deployment are equal. A process holds the configuration, bounded caches,
and the requests and sockets that it serves at the moment. It never holds the only copy of
something that another gateway needs. If a process dies, its WebSocket sessions are lost,
and PostgreSQL still knows what they had reserved.

## Packages

| Package | Job |
| --- | --- |
| `cmd/polaris` | starts and stops the process, connects the parts, runs the maintenance |
| `internal/config` | loads, merges and validates the configuration |
| `internal/gateway` | composes the HTTP server: `routes.go` lists every route and its middleware |
| `internal/gateway/middleware` | what every request passes through before its handler |
| `internal/gateway/endpoint` | what all handlers that call a provider share: strict decoding, choice of the model, dispatch within the budget |
| `internal/gateway/conversation` | interactions, chat completions, responses, messages, token counting |
| `internal/gateway/{media,video,realtime,uploads}` | embeddings, images and audio; video jobs; WebSocket sessions; files |
| `internal/gateway/{projects,evaluation,analytics,discovery,operations,broker}` | control planes, reports, model lists, health and metrics, MCP |
| `internal/protocol/v1` | the canonical interaction: items, events, validation, and the reducer that turns events back into an interaction |
| `internal/modality` | requests and answers as providers get and give them, one file per modality |
| `internal/provider` | the registry of configured models, and one package per provider |
| `internal/provider/common`, `internal/transport` | wire formats and the HTTP client that adapters share |
| `internal/{execution,reliability,routing}` | attempt budget and deadline of a request; circuits, load shedding, hedging; order of the candidates |
| `internal/pricing` | what usage costs |
| `internal/{guardrails,semcache}` | policies on text; the semantic cache |
| `internal/durable` | the PostgreSQL repositories of projects: identities, budgets, idempotency keys, jobs, sessions, migrations |
| `internal/store` | files, usage records and audit events; the evaluation control plane; cache and object store |
| `internal/files` | copies of files at providers, and the deletion of everything outside the database |
| `internal/apierror` | the errors of the API, and what a provider's failure means |
| `pkg/client`, `sdk/typescript`, `web/console` | the public clients and the administrative console |

Dependencies point from the outside in. `make lint` enforces that

- the canonical protocol knows no gateway, provider, storage or Gin,
- `apierror`, `modality`, `obs` and `transport` know neither the gateway nor a provider,
- providers and tools know no gateway.

These rules have no linter:

- An interface belongs to the package that uses it, and names only what that package needs.
  No handler gets a store that can do everything. In production the routes cannot reach the
  tables of the evaluation control plane at all (`internal/gateway/persistence.go`).
- A handler returns its error. `httputil.WriteError` alone renders errors, so all of them
  have the same shape.
- What several requests share is passed in, not kept in package variables.

## The life of a request

The middleware runs in this order (`internal/gateway/routes.go`):

1. The request gets its ID and the **snapshot** of the configuration that is valid for it
   until it ends, whatever is reloaded meanwhile.
2. Tracing, access log and metrics start. They report when the request ends, also if it
   panics, is refused, or breaks off.
3. CORS, load shedding, the **execution scope** with the deadline and the attempt budget,
   and the body limit.
4. For `/v1`: authentication, rate limit, budget, usage record.

A handler that calls a provider then goes through these steps:

1. **Read.** A body with a `Content-Encoding` is refused before it is read. JSON is decoded
   strictly: member names have to be spelled exactly, and repeated or unknown members are
   errors that name their path.
2. **Choose** the model behind the requested name, and the fallbacks.
3. **Check** that the caller may use the model, that it has the needed capabilities, and that
   the [provider manifest](#providers-and-their-manifests) admits the operation.
4. **Apply** the guardrail policies to the text of the request.
5. **Look** into a cache, if one is on for the operation. A hit costs nothing.
6. **Reserve** what the request can cost at most.
7. **Mark** the reservation as dispatched, durably, before anything is sent.
8. **Call** the provider. If that fails, the rules for [failures](#failures) decide what
   comes next.
9. **Answer**, after the guardrail policies for the output have run.
10. **Settle.** The outcome of the request goes to the budget, the idempotency key, the usage
    record, the metrics and the log, all from the same data.

The steps that involve others, for a request that succeeds:

```mermaid
sequenceDiagram
    participant A as Application
    participant G as Gateway
    participant D as PostgreSQL
    participant P as Provider
    A->>G: Request with a key
    G->>D: Who is this, and what may they do?
    Note over G: Read strictly, choose the model,<br/>check the manifest and the guardrails
    G->>D: Reserve the highest cost
    alt no room in a budget
        G-->>A: 429 budget_exceeded
    else reserved
        G->>D: Mark the reservation as dispatched
        G->>P: Call the model
        P-->>G: Answer and usage
        G-->>A: Answer
        G->>D: Settle what it has cost
    end
```

## Conversations

`POST /v1/interactions` is the canonical endpoint. An interaction consists of ordered items:
messages with text, images, audio and files, function calls and their results. A stream is a
sequence of typed events with gapless sequence numbers and exactly one terminal event.
Applied in order, the events give the same interaction as the unary answer. The reducer in
`internal/protocol/v1` is that rule in code.

Three more endpoints speak the formats of other APIs: `/v1/chat/completions`,
`/v1/responses` and `/v1/messages`. They are **projections**: what they cannot represent is
refused with HTTP 422 and a list of all offending fields, before a provider is called.
Nothing is dropped silently. If the chosen provider speaks the format of the request itself
and nothing in the request needs the gateway's translation, the request is passed on as it
is. Some options exist only on this way. They rule out targets that do not speak the format.

State that a provider keeps for its customer never passes, not even natively: file IDs,
stored responses, containers and MCP servers. They belong to the account of the gateway,
and another project could name them, too.

The gateway holds a stream back until the first content arrives, for at most 64 events or 15
seconds. Until then a failure of the provider is an ordinary HTTP error or leads to a
fallback. Afterwards it can only be an error event.

Opaque state of a provider that belongs to a function call, for example Google's thought
signatures or OpenAI's encrypted reasoning, travels with the call: as `provider_state` in
interactions and as `extra_content` in Chat Completions.
Clients return it with the call, and only the provider that issued it reads it.

## Choosing a model

A name in a request is, in this order: the ID of a configured model, an alias, a selector,
or an alias or family from the bundled catalog. A name from the configuration always wins
over one from the catalog, even if its model is not available. An ID or alias stands for
exactly one model. A family or a selector stands for the best admitted one, and the
`routing` hints of a request can narrow or reorder that choice.

A routing policy can change the order of the candidates: `static`, `round_robin`,
`least_latency`, `cost_optimized` or `adaptive`. The headers `X-Polaris-Resolved-Model`,
`X-Polaris-Resolved-Provider`, `X-Polaris-Routing-Mode` and `X-Polaris-Fallback` say who
answered and why.

## Failures

Every round trip to a provider is an **attempt**: retries, fallbacks, hedges, redirects, and
the handshakes of WebSockets. All attempts of a request share its deadline and one budget
(`reliability.attempt_budget`, 16 by default). A provider's body also has an idle limit, so
a stream that falls silent does not hold a request until the deadline.

What follows a failed call depends on its class (`apierror.Class`):

| Class | Examples | What follows |
| --- | --- | --- |
| Final | malformed request, blocked content | the caller gets the error |
| Transient | 429, 5xx, timeouts, broken streams | fallback, charged to the retry budget |
| Account | wrong credential, exhausted quota, no access to the model | fallback for free, logged as an error |
| Refused | the gateway itself did not send the request, because the circuit is open | fallback for free |

- A final error of the first model ends the request, because the others would refuse it as
  well. A final error of a fallback does not: the next one is asked.
- The same model is asked again after a 429 or 5xx if the adapter says that repeating is
  safe, as for a chat, and after a broken connection only if the request was never sent.
- A hedge starts a second call if the first is slow. The loser is canceled. Only unary
  conversations are hedged.

**Circuits** exist per provider and model, and once more per provider for its connection.
Only failed connections count for the provider as a whole. Errors that the caller caused, or
a caller who left, never count. An open circuit lets a few requests through after a while,
and closes when they succeed.

The **retry budget** limits retries and fallbacks of the whole process to a share of its
recent successes, so that an outage is not made worse. **Load shedding** refuses requests
above a number of concurrent ones, for the gateway and per provider.

## Money

Amounts are integers in nano-USD. Hard budgets are rows in PostgreSQL, with one row per
budget and window (`daily`, `monthly`, `lifetime`, in UTC), and a check that what is spent
plus what is reserved never exceeds the limit.

1. **Reserve.** The estimate takes the longest answer that the request allows, and adds up
   every model that failover or hedging might use. If parts of the request have no known
   bound, the amount comes from `control_plane.admission`. If a budget has no room, the
   answer is 429 `budget_exceeded`, and no provider is called. Requests that can only reach
   free models reserve nothing.
2. **Mark.** The reservation is marked as dispatched before the first call. One that was
   never marked is released, also after a crash.
3. **Settle.**

| What happened | What the request costs |
| --- | --- |
| No provider worked: the circuit was open, there was no connection, or every call was answered with an HTTP error | nothing |
| The usage is complete and has a price | what the usage costs, even above the reservation |
| Anything else: usage missing, stream broken off, no price for a part, process crashed | at least the whole reservation |

HTTP 408, 502, 504, and those from 520 on except 529, say nothing about whether the
provider worked, so they belong to the last row.

A cost above the reservation is booked in the same statement, up to the limit of each
window, and leaves an event in the audit trail. [Pricing](./PRICING.md) describes how
prices are found.

## Idempotency

Creations that must not happen twice take an `Idempotency-Key`: videos, files, service
accounts, API keys and budgets. PostgreSQL stores a claim for the key, per project and
operation, with a hash of the request.

- The same request with the same key gets the stored answer, with `Idempotency-Replayed: true`.
- Another request with the same key gets 409 `idempotency_key_reuse`.
- As long as the first request runs, others get 409 `idempotency_in_progress`.
- The key is free again if the request ended before any provider can have begun to work.
- If a provider may have worked but the gateway does not know the result, the key answers 409
  `idempotency_indeterminate`. The gateway never repeats such a request by itself.

Creations of the control plane store the resource, the audit event and the answer in one
transaction. An answer that contains a new API key is stored encrypted, with a key derived
from the pepper. The files API has claims of its own, because it can compare the content of
a file only after it has arrived.

## Video jobs

A video job is a record in PostgreSQL. It exists before the provider is called, and gets the
provider's job ID as soon as that is known.

```mermaid
stateDiagram-v2
    direction LR
    state "not finished" as open {
        direction LR
        queued --> processing
    }
    [*] --> open
    open --> completed
    open --> failed
    open --> canceled
    open --> indeterminate: the provider's<br/>answer was lost
```

A caller who hangs up does not stop a submission. If it is unknown whether the provider
accepted the job, for example after a timeout, the job is `indeterminate`: it is reported
with 202, costs its reservation, and is not sent again. `GET` asks the provider for the state
until the job has an outcome. The first outcome stays.

There is no worker process. The repository can lease jobs to workers with fencing tokens,
but nothing in this version uses that.

## Realtime sessions

A session begins with an HTTP request that answers with a WebSocket address and a secret. The
secret is a signed token that says what the session may do: project, credential, provider,
model, deployment, reservation, expiry. The session ID in the address is random and is no
credential.

The database lets each session be claimed once, whichever gateway the socket reaches, and
checks then that the credential is still active. After that the session belongs to this
process. It ends with a close code that says why: 1000 for a normal end, 1001 at its
deadline, 1008 and 1009 for limits, 1012 when the gateway stops.

A session reserves the highest cost of **one** answer. Before each further answer begins, the
gateway charges what the earlier ones have cost. If the budget has no room, the client gets
an error event and can try again later. An answer without reported usage costs the maximum of
one answer. Automatic turn detection would let the provider begin answers by itself, so
sessions of projects have to use manual turns.

If a gateway crashes, the maintenance ends its sessions two minutes after they have expired
and charges what was reserved.

## Files

A file is a record in PostgreSQL and an object in S3. Its ID says nothing about where it is,
and the object's key is not a permission.

An upload is written to a temporary file first, which only the process can read. Size, digest
and media type are checked there. Then the project's quota is reserved, the object is stored,
and the file becomes visible. A download compares size and digest while it streams. If they
differ, the connection breaks off before the last part, so that a damaged file never looks
complete.

**Copies at providers** are made when a conversation names a file and the provider wants an
upload. A copy belongs to the exact connection, model, operation and purpose for which it was
made, and a lease in PostgreSQL makes sure that several gateways make it only once. Some
providers delete files by themselves, Google after two days. The next request in the last
five minutes before that makes a new copy.

**Deleting** marks the record first, which makes the file unreachable at once. The maintenance
then deletes the object and the copies, repeats what fails, and removes the record at last.
Expired files and uploads that were broken off go the same way.

Every object and copy remembers the connection that it was stored with. After a rotation the
old connection has to stay in the configuration, for deletion only, until nothing needs it.
Otherwise the gateway does not start. Copies at providers that belong to an old connection
are deleted a day after they were made. Until then, gateways with the old configuration can
go on using them.

## Media from elsewhere

URLs in requests are fetched only if the operator allows it, through a client that refuses
private and special addresses, checks each redirect, and connects to the address that it has
checked. Bodies are bounded, and the type is taken from the content.

Generated videos are streamed to the caller and never held in memory. Where a provider
answers with the address of a video, the same client fetches it.

## Caches

The **exact cache** (`cache.response_cache`) serves embeddings, whose result depends on the
request alone. Its keys contain the project, the permissions, guardrails, routing, the
provider's connection, and the version of the format, so an entry is never shared across any
of these.

The **semantic cache** answers a chat completion with the answer to a similar question. It is
experimental and refused in production. See [Semantic Cache](./SEMANTIC_CACHE.md).

`X-Polaris-Cache` says what a cache did. An unreachable cache costs speed, nothing else.

## What the stores are for

**PostgreSQL** holds everything that has to be right: identities, budgets, idempotency keys,
jobs, sessions, files, usage and the audit trail. The migrations in
`internal/durable/schema/migrations` have checksums, run under a lock, and are applied only by
`polaris --migrate`. A gateway refuses to start on another version of the schema.

Work that several gateways could do is leased with a fencing token, so that one that was
paused cannot finish what another has taken over. Every gateway runs the maintenance once a
minute, and `FOR UPDATE SKIP LOCKED` divides the work among them:

- end the sessions, jobs and reservations of crashed processes,
- delete expired idempotency keys, finished sessions and reservations after 7 days, and
  finished jobs after 8,
- delete usage records and audit events when their retention is over,
- delete expired files, and copies that are no longer needed.

**Valkey** counts requests for the rate limits and holds the response cache. If it fails, the
rate limiter refuses requests in production (`fail_mode: closed`), and the gateway reports
that it is not ready.

**S3** holds the contents of files.

## Identity

```mermaid
flowchart LR
    organization["Organization"] --> project["Project"] --> membership["Membership"] --> account["Service account"] --> key["API key"]
```

Production reads the identity from PostgreSQL for every request, so a revoked key stops
working at once. Keys are stored as salted hashes with a pepper that is not in the database.
Permissions are actions such as `interaction:create`. Every query for a resource contains the
project of the caller, and nothing in a request can name another one. See
[Authentication](./AUTHENTICATION.md).

## Providers and their manifests

An adapter translates one operation for one provider. It does not choose models, retry on its
own account, or store anything. [Adding a Provider](./ADDING_PROVIDER.md) shows how to write
one.

A **manifest** declares per operation what has been shown to work, with evidence and an expiry
date. The registry asks it at every dispatch. `certified` needs evidence that is current and
has the right checksum. Everything else is `quarantined`, and admitted only if the operator
allows it with `provider_manifests.allow_quarantined`. An operation or feature that no manifest
declares is refused with 503 `provider_operation_ineligible`, also then. The manifests that
Polaris ships are all quarantined and declare the plain form of each operation. See
[Providers](./PROVIDERS.md#runtime-gate).

## Configuration and reload

The whole configuration is read into an immutable snapshot. A file with an unknown key, a
missing reference or a contradiction is refused, and all problems are reported together.

`SIGHUP` or a changed file builds a new snapshot. It replaces the old one in one step, or not
at all. Running requests keep theirs. What belongs to the start of the process cannot be
reloaded: listeners, stores, the auth mode, peppers, provider connections. Old signing keys
have to stay in the file, because tokens that they signed are still in use.
[Configuration](./CONFIGURATION.md) lists the settings.

## Timeouts and shutdown

`server.write_timeout` limits how long a caller may take to accept each part of an answer, and
`server.read_timeout` how long it may pause while it sends a body. Neither limits the whole
request, which ends at its deadline (`reliability.attempt_budget.request_deadline`).

When the process is told to stop:

1. `/ready` answers 503, and the maintenance stops.
2. For `server.drain_delay` everything goes on, so that load balancers can take notice.
3. No new connections are accepted, and realtime sessions are told to end.
4. Whatever is not finished `server.shutdown_timeout` after the signal is cut off, and gets
   five more seconds to record what it has cost.
5. Usage records, audit events and traces are written out.

A second signal ends the process at once.

## Observability

- **Logs** are structured, one line per request. They contain IDs, codes and counts, and never
  prompts, answers or credentials.
- **Metrics** have labels with few values. Only those of circuits and health name models,
  and the configuration limits how many there are.
- **Traces** follow the caller's trace and its decision whether to sample.
- **Usage records** say where token counts and costs come from, because an estimate is not a
  measurement.
- **Audit events** of the control plane are stored in the same transaction as the change.
  Those of files are written shortly after.

Usage records and audit events are written in the background. Each row has an ID from the
start, so that a repeated write does not store it twice. A full queue drops usage records and
counts them, but never delays a request.

Production has a second, private listener (`observability.metrics.listen_address`) for
`/ready` and `/metrics`. The public one answers `/health` only, which says that the process
is alive and nothing about its dependencies.

## Deployment

One static binary, PostgreSQL, a Valkey-compatible cache and S3-compatible storage, behind an
ingress that terminates TLS. The connections to all three verify certificates. The Compose
files in `deployments/` are the reference for local use and tests. There is no worker process
and no Helm chart, and nothing here needs a message queue: see
[ADR 0007](./adr/0007-postgres-authority.md) for what would have to change first.

## What keeps this true

- Every test of the gateway holds its requests and answers against the OpenAPI document, and
  every event of a session against the AsyncAPI document (`internal/contracttest`).
- The integration tests run on real PostgreSQL, Valkey and S3 servers. One of them starts a
  production gateway, cuts its connections, and restores them.
- All tests run with the race detector. Decoders that read foreign input have fuzz tests.
- `make verify` runs everything that a release needs. The
  [runbook](./RELEASE_RUNBOOK.md) describes the release itself.
