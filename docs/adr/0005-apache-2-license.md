# 0005: Apache-2.0 license

- Status: accepted

## Context

Polaris is infrastructure meant to be embedded in other companies' stacks and
imported as a Go/TypeScript SDK. The project's original AGPL-3.0 license can
require source disclosure for modified versions made available over a network
and creates procurement friction for some commercial adopters. That conflicts
with the project's goal of low-friction embedding and integration.

## Decision

License Polaris under **Apache-2.0**. Apache-2.0 is permissive (safe to embed and
redistribute subject to its terms) and includes an explicit patent grant. A
`NOTICE` file plus a `REUSE.toml` (REUSE 3.3, SPDX) declare copyright and
third-party provenance. Go dependency license checks and lockfile-derived npm
notices cover the code distributed in the binary, SDK, and console artifacts.

## Consequences

- Polaris does not impose reciprocal source-disclosure obligations on software
  that imports the Go or TypeScript SDK; adopters remain responsible for
  complying with Apache-2.0 and their other dependencies.
- The relicense required confirming sole authorship and clean dependency
  provenance (a hard gate in the release runbook).
- CI enforces license hygiene continuously (`make license-check`,
  `make reuse-check`), so a future dependency with an incompatible license fails
  the build rather than shipping.
