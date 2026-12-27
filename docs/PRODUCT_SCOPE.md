# Product scope

What Polaris does, how far you can rely on it, and what it leaves to others.

## Levels

| Level | Meaning |
| --- | --- |
| **Stable** | The contract describes it. It keeps projects apart, works with many gateways at once, has limits, and accounts for its costs. A change that breaks clients needs a new minor version and a note in the changelog. |
| **Preview** | It works, but only in the evaluation modes, and it may change in any version. |
| **Experimental** | It is off by default and may change or disappear. |

> [!NOTE]
> A level belongs to a function, not to a provider. A stable function still depends on a
> provider that does what its documentation says. [Providers](./PROVIDERS.md) tells which
> of them somebody has verified. In v0.1.0 that is none: see the
> [project status](./PROJECT_STATUS.md).

## Functions

| Function | Routes | Level |
| --- | --- | --- |
| Conversations with text, images, recordings, documents, functions, and JSON output | `/v1/interactions` | stable |
| The same in the formats of OpenAI and Anthropic, for existing clients | `/v1/chat/completions`, `/v1/responses`, `/v1/messages` | stable, but [deprecated](./API_REFERENCE.md#formats-of-openai-and-anthropic) for new applications |
| Counting tokens | `/v1/tokens/count` | stable |
| Embeddings | `/v1/embeddings` | stable |
| Files | `/v1/files` | stable |
| Images | `/v1/images/generations`, `/v1/images/edits` | stable |
| Videos | `/v1/videos` | stable |
| Speech and transcripts | `/v1/audio/speech`, `/v1/audio/transcriptions` | stable |
| Realtime audio and live transcripts over WebSockets | `/v1/realtime/sessions`, `/v1/audio/transcriptions/stream` | stable |
| Models, abilities, and prices | `/v1/models`, `/v1/model-capabilities` | stable |
| Projects with service accounts, keys, hard budgets, reports, and an audit trail | `/v1/project`, `/v1/service-accounts`, `/v1/api-keys`, `/v1/budgets`, `/v1/usage`, `/v1/admin/…` | stable |
| Tools and MCP | `/mcp`, `/v1/tools`, `/v1/toolsets`, `/v1/mcp/bindings` | preview |
| Keys, policies, and budgets of the evaluation modes, and SQLite | `/v1/projects`, `/v1/policies`, `/v1/virtual_keys`, `/v1/keys` | preview |
| [Semantic cache](./SEMANTIC_CACHE.md) | | experimental, refused in production |
| [Guardrails](./GUARDRAILS.md) that ask another model or a webhook | | experimental |
| Routing by costs and speed (`cost_optimized`, `least_latency`, `adaptive`) | | experimental |

Tools and MCP stay out of production until their definitions belong to projects in
PostgreSQL.

## What Polaris leaves to others

- music, podcasts, meeting notes, live interpreting, and translation services,
- the cloning and management of voices,
- the batch interfaces of providers,
- the extraction of text from documents, search in them, and knowledge bases,
- agents, workflows, the management of prompts, and stored conversations,
- WebRTC, and realtime sessions that survive the process that serves them.

Applications can build these on top of interactions and files. For a new function, there
have to be several providers that offer it, a contract that fits all of them, and an
accepted [decision record](./adr/README.md).
