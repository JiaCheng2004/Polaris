# Project status

**v0.1.0 is the first release of Polaris.** The gateway, its contracts, and its clients are
complete and tested. The last step is still open: the adapters for the providers have been
tested against imitations, and nobody has recorded a run of this version against the real
APIs.

> [!WARNING]
> v0.1.0 was released without the [live checks](./PROVIDER_VALIDATION.md). "Stable" is
> therefore a promise about the contract of Polaris, and no proof that a provider does what
> its adapter expects. Test every operation that you need with your own account before you
> depend on it.

| Part | State | What it means for you |
| --- | --- | --- |
| Gateway: API, projects, keys, budgets, jobs, files | tested, also with several gateways, crashes, and load | ready to use |
| Clients for Go and TypeScript | tested against the contract | ready to use |
| SDKs of OpenAI and Anthropic, Claude Code | tested through a gateway with imitated providers | ready, with a model that you have tried |
| Adapters of the 17 providers | tested against imitations only | try them with your own keys first |
| Tools, MCP, semantic cache | preview or experimental | only in the evaluation modes |

## What to know before you use it

- **Production refuses all providers until you accept that.** Without evidence, no
  operation is certified, and a production gateway answers with 503
  `provider_operation_ineligible`. You can accept the risk in the configuration. Then text
  works, but functions, images, files, JSON output, and reasoning need
  [manifests of your own](./PROVIDERS.md#runtime-gate).
- **Production needs PostgreSQL, Valkey, and S3**, all of them over TLS. SQLite and the
  cache in memory are for evaluation.
- **Tools, MCP, and the semantic cache** work only in the evaluation modes.
- **Speech** is offered by ByteDance only.
- **Realtime sessions** of projects use manual turns, because otherwise a session could
  exceed the budget. Browsers cannot open them without a server in between.
- **Projects** are created [on the command line](./AUTHENTICATION.md#the-first-administrator),
  not over the API.

[Product scope](./PRODUCT_SCOPE.md) lists all functions and their level.

## What has been tested, and how

| Test | Shows that | Does not show that |
| --- | --- | --- |
| Unit and fuzz tests | rules, limits, state machines, and malformed input are handled | the outside world behaves as assumed |
| Tests with simulated providers | requests and answers follow the documentation of the providers | the documentation is right, or your account may use a model |
| Contract tests | the gateway, both clients, and the documents agree with the contract | every provider can do everything in it |
| Integration tests with PostgreSQL, Valkey, and S3 | budgets, keys, jobs, and files stay correct with several gateways and after crashes | your backups and failover work |
| Tests of the images and Compose stacks | the shipped configuration starts and answers | your network and certificates are right |
| [Load checks](./LOAD_TESTING.md) | the gateway copes with this load, on this computer | it does on yours |
| [Live checks](./PROVIDER_VALIDATION.md), **not run for v0.1.0** | an ability of a model worked, with one account, at one time | it still does |

## Before a release

1. `make verify` passes in a fresh checkout.
2. No serious defect is known.
3. The live checks have passed for at least one provider of every function that needs
   one, and the evidence is in its manifest. If not, this page and the notes of the
   release say so. In v0.1.0 this is open for every function.

The [release runbook](./RELEASE_RUNBOOK.md) has the steps.

## Versions

Before 1.0, a minor version can break a contract, with a note on how to migrate. A patch
version does not. Pin the versions of the program, the images, and the clients, and test
the operations that you need with your own accounts.
