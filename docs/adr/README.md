# Architecture Decision Records

ADRs record decisions that should survive implementation refactors. Each record
has a status: `accepted`, `superseded`, or `deprecated`. Accepted records are
normative unless a later accepted record explicitly supersedes them.

| ADR | Decision | Status |
| --- | --- | --- |
| [0001](./0001-stateless-config-driven.md) | Stateless, config-driven gateway | Superseded by 0007 and 0011 |
| [0002](./0002-strict-layering.md) | Strict package layering | Accepted |
| [0003](./0003-wire-compatibility.md) | OpenAI-shaped canonical contract | Superseded by 0006 |
| [0004](./0004-reliability-and-frontier-features.md) | Broad frontier feature bundle | Superseded by 0009 and 0010 |
| [0005](./0005-apache-2-license.md) | Apache-2.0 license | Accepted |
| [0006](./0006-canonical-interactions.md) | Canonical interactions and explicit projections | Accepted |
| [0007](./0007-postgres-authority.md) | PostgreSQL authority and durable-work primitives | Accepted |
| [0008](./0008-tenant-admission.md) | Unified tenancy, admission, and idempotency | Accepted |
| [0009](./0009-provider-certification.md) | Operation-level provider certification | Accepted |
| [0010](./0010-pre1-scope-reset.md) | Pre-1.0 product scope reset | Accepted |
| [0011](./0011-production-topology.md) | Gateway-plus-managed-dependencies production topology | Accepted |
| [0012](./0012-config-v3.md) | Strict configuration v3 | Accepted |

Three early decisions did not hold, and later ones took their place:

```mermaid
flowchart LR
    a1["0001<br/>Stateless gateway"] --> a7["0007<br/>PostgreSQL authority"]
    a1 --> a11["0011<br/>Production topology"]
    a3["0003<br/>OpenAI-shaped contract"] --> a6["0006<br/>Canonical interactions"]
    a4["0004<br/>Frontier features"] --> a9["0009<br/>Provider certification"]
    a4 --> a10["0010<br/>Scope reset"]
```

Use the next four-digit number. State the context, decision, alternatives,
consequences, and migration. Do not edit an accepted decision to reverse it;
add a superseding record.
