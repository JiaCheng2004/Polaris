# Response caches

Polaris can answer some requests from memory. Both caches are off by default, and an answer from
them costs nothing: it reserves no budget, and its usage record has the cost source `cache_hit`.
It is the stored answer as it was, with its `id`.

| `X-Polaris-Cache` | Meaning |
| --- | --- |
| `hit` | answered by the exact cache |
| `hit-semantic` | answered by the semantic cache |
| `miss` | a provider answered, and the answer may have been stored |
| `bypass` | the request cannot use a cache |
| `degraded` | the semantic cache was not available, so a provider answered |

## The exact cache

It keeps **embeddings**, because the same text always has the same embedding. All other
operations bypass it.

```yaml
runtime:
  cache:
    response_cache:
      enabled: true
      ttl: 1h
      max_entries_per_model: 1000
```

Two requests share an answer only if they ask the same model for the same thing, and if they
come from the same project with the same permissions. Changing the guardrails, the routing or the
connection to the provider starts a new cache. For new credentials of another account, change
the `deployment_id` of the provider, because Polaris does not compare credentials.

The answers are in Valkey if there is one, otherwise in the memory of the process. When the limit
is reached, the oldest answer makes room. Answers of more than 1 MiB are not kept.

## The semantic cache (experimental)

It answers a question with the stored answer to a **similar** question. It works in the
evaluation modes only, since the embedding of a question is not part of the budget yet.

> [!WARNING]
> The answer can be wrong: two sentences with almost the same words can need opposite answers.
> Use this cache for questions with one right answer for everyone, never for permissions,
> personal data, or facts that change.

```yaml
runtime:
  cache:
    response_cache:
      enabled: true
      ttl: 1h
      max_entries_per_model: 1000
      similarity_threshold: 0.95
      semantic:
        enabled: true
        embedding_model: openai/text-embedding-3-small
        max_turns: 4
        max_temperature: 0.3
```

A request can use it if all of this is true:

- It is a request to `/v1/chat/completions` without `stream`, and has only text: no tools, no
  response format and no stop sequences.
- It has a `temperature` of at most `max_temperature`. A request without one uses the default of
  the provider, which is usually high. The header `X-Polaris-Cache-Control: semantic` asks for the
  cache regardless of the temperature. It is the only way for models that accept none, such as
  GPT-6.2.

The last `max_turns` messages are compared by their similarity, and everything before them, such as
the system prompt, has to be equal. Like in the exact cache, projects and permissions are kept
apart. Guardrails come first: the cache sees the redacted question and stores the redacted answer.
Only whole answers are stored, none that was cut off, filtered or refused.

> [!TIP]
> No threshold is right for every model and every subject. Start high, and compare the answers
> that come with `hit-semantic` to fresh ones.

If the embedding model fails five times in a row, the cache pauses for 30 seconds, and requests go
to their providers. The questions are kept in the process, so replicas have different ones, and a
restart forgets them.

```bash
curl -X POST http://localhost:8080/v1/admin/cache/purge \
  -H "Authorization: Bearer $POLARIS_ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model": "openai/gpt-6.2-sol"}'
```

makes the process forget the questions about one model. `project` selects a project, and without a
body it forgets all. The exact cache has no such command: its answers end with their `ttl`.
