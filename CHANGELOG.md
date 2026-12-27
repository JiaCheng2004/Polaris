# Changelog

What users and operators notice, newest version first. The versions follow
[Semantic Versioning](https://semver.org/). Before 1.0, a new minor version can break a
contract, and then says how to migrate.

## [Unreleased]

## [0.1.0] - 2026-12-26

The first release of Polaris, a self-hosted gateway between applications and AI providers.

```bash
docker run --rm -p 127.0.0.1:8080:8080 -e OPENAI_API_KEY ghcr.io/jiacheng2004/polaris:0.1.0
```

starts a first gateway with your key of OpenAI. The
[quick start](./README.md#quick-start) goes on from there.

> [!IMPORTANT]
> This version was released without checks against the real APIs of the providers. The adapters
> have been tested with simulated providers only, so no operation of a provider is certified. In
> production, the gateway refuses all of them until you
> [accept this risk](./docs/PROVIDERS.md#runtime-gate).
> [Project status](./docs/PROJECT_STATUS.md) says what has been tested and what has not.

### What is in it

- **One protocol for conversations.** `POST /v1/interactions` takes text, images, recordings,
  documents, functions, and a schema for JSON answers. It returns typed items, or a stream of
  typed events, and counts every kind of token. Between function calls, Gemini and OpenAI
  models keep their reasoning.
- **Existing clients keep working.** The formats of OpenAI (`/v1/chat/completions`,
  `/v1/responses`) and Anthropic (`/v1/messages`) reach every model. Whatever a format or a
  model cannot express is refused with a list of the reasons, and never dropped. There are
  [recipes](./docs/INTEGRATION_RECIPES.md) for the SDKs, Claude Code, and Ollama.
- **Other media.** Embeddings, images, speech, transcripts, realtime audio, and videos, whose
  jobs survive a restart of the gateway.
- **Files** from an upload or a URL, verified by their hash, copied to a provider when a model
  needs them, and deleted everywhere when they expire.
- **Projects** with service accounts, keys, roles, and an audit trail in PostgreSQL. A hard
  budget reserves the cost before a provider is called and counts in nano-dollars.
- **Reliability.** Retries, hedged requests, and fallbacks share one limit and one deadline.
  Every model has a circuit breaker of its own. Idempotency keys keep videos, files, and
  administrative changes from being made twice.
- **17 providers** with a catalog of current models and prices. A
  [manifest](./docs/PROVIDERS.md#runtime-gate) of each one records what somebody has verified.
- **Guardrails** against personal data, secrets, listed terms, and prompt injection, in
  requests, answers, and streams.
- **MCP** as a preview, in the revision 2026-07-28 and in older ones: a server with the tools of
  the gateway and of others, a proxy, and OAuth.
- **Operation.** A strict configuration that names every mistake with its file and line, reload
  without a restart, metrics with a dashboard, traces, and an administration console.
- **Contracts** for every route, event, and setting: OpenAPI, AsyncAPI, and JSON Schema. The
  tests compare all requests and answers of the gateway with them. Clients for Go and TypeScript.
- **Verifiable releases.** Reproducible archives, signed checksums, SBOMs, and provenance, also
  for the container image. [How to verify them](./docs/RELEASE_RUNBOOK.md#verify-a-release).

### Known limits

- In production, the shipped manifests admit only the plain form of each operation, also after you
  have accepted the risk: no functions, images, or files in conversations, no JSON output, no
  reasoning. For these, [keep manifests of your own](./docs/PROVIDERS.md#runtime-gate).
- MCP, tools, and the semantic cache work only in the evaluation modes.
- Speech comes from ByteDance only. OpenAI has shut down its video models and ends its speech
  models in January 2027, so both are gone. Videos come from Google Vertex AI, ByteDance, and
  Replicate.
- Realtime sessions of projects need manual turns, because otherwise a session could exceed the
  budget. Browsers cannot open them without a server in between.
- Projects are created on the command line, not over the API.

### If you have used the branch `main` before

`main` called itself 1.0.0, but no such version was ever released. This one replaces it, and
numbers begin again at 0.1.0.

**Configuration**

- Files begin with `version: 3`. Then start the gateway: it lists everything that has to change,
  each with file and line. Settings that it does not know are errors now.
- `cache.rate_limit.window`, `transport.retry.backoff`, `fallbacks[].on`, and
  `auth.admin_key_hash` had no effect and are gone. So are `tools.local`, because the built-in
  tools are always available, `auth.external.cache_ttl`, because every signature is checked, and
  `files.understanding`: models that can read a file get the file itself.
- Without a signing key in `security.token_signing`, download links, realtime sessions, and the
  ids of video jobs end with the process. They no longer depend on the keys of the providers.
- The catalog has new models, and the shipped aliases lead to them. For models that it does not
  know, state [their abilities](./docs/CONFIGURATION.md#providers-and-models) yourself.

**API**

- Videos moved from `/v1/video/generations` to `/v1/videos`, and realtime audio from
  `/v1/audio/sessions` to `/v1/realtime/sessions`.
- Gone are music, podcasts, meeting notes, interpreting, translations, voices, batches, and
  `/v1/files/{id}/materialize`, and the providers ElevenLabs and MiniMax.
  [Product scope](./docs/PRODUCT_SCOPE.md) says why.
- Unknown, repeated, and misspelled members of a request are errors, also when they differ only
  in upper and lower case. Options without a counterpart are refused with 422
  `compatibility_projection_not_supported`, whose `translation_plan` lists all of them.
- A model that always reasons refuses a request to switch reasoning off.
- The description of a file has neither `origin_url` nor `materialized_providers`. Polaris does
  not store the address of a file any more, because it can contain a signature.
- [Media](./docs/API_REFERENCE.md#media-in-requests) is given by a web address or by its content.
  Addresses in cloud storage and Google's `file_search` are refused.

**Deployment**

- Databases of the evaluation modes, SQLite or PostgreSQL, are taken over with their projects,
  keys, and files. Make a copy first, because there is no way back.
- Production is new: `deployment.profile: production` and `auth.mode: project` need a **fresh**
  PostgreSQL database. Run `polaris --migrate` and `polaris --bootstrap-project-admin`, then
  create the accounts and keys again. Old databases are refused before anything changes.
- PostgreSQL, Valkey, and S3 need verified TLS in production. Readiness and metrics have a
  private listener of their own.
- `./scripts/stack.sh` starts the Compose stacks. The one for development uses PostgreSQL 18 and
  Valkey in place of PostgreSQL 17 and Redis, with new volumes. The image with the console is the
  target `console` of `deployments/Dockerfile`.
- Three metrics have new names: `polaris_estimated_cost_usd_total`,
  `polaris_semcache_savings_usd_total`, and `polaris_rate_limit_degraded_total`.

**Clients**

- The npm package is called `@jiacheng2004/polaris` in place of `@polaris/sdk`, and covers the
  whole API.
- The Go client follows the contract type by type, so expect changed names. It needs Go 1.27.5,
  like the gateway.

### Security

If you run `main`, upgrade because of these:

- The public ID of a realtime audio session could be turned into its secret, because the
  signature did not cover what a token is for. Whoever saw the address of a session, for example
  in a log, could use it.
- Callers could name files in the operator's own cloud storage, `s3://` with Bedrock and `gs://`
  with Google, and have a model work with them.
- A gateway without authentication obeyed every web page that its user visited, because a page
  can send requests to `localhost` without asking. Such a gateway now refuses pages that
  `cors.allowed_origins` does not list, and on a local address also requests for a foreign host
  name.
