# API reference

[`spec/openapi/polaris.v1.yaml`](https://github.com/JiaCheng2004/Polaris/blob/main/spec/openapi/polaris.v1.yaml)
describes every request and answer, and
[`spec/asyncapi/polaris.v1.yaml`](https://github.com/JiaCheng2004/Polaris/blob/main/spec/asyncapi/polaris.v1.yaml)
the events of streams and sockets. The tests of the gateway hold it to both. This
page explains how the parts belong together and what a schema cannot say.

## Basics

The examples call `http://127.0.0.1:8080`. Send the API key as
`Authorization: Bearer <key>`. [Authentication](./AUTHENTICATION.md) explains where
keys come from.

### Requests

- Bodies are JSON, except for the uploads of files, images, and recordings, which are
  forms.
- Every member must be known, spelled exactly, and given once. A mistake is refused,
  and `error.param` names the place, for example `messages[0].content`. An optional
  member that is `null` counts as absent.
- A model is named by `provider/model`, by an alias, or by a selector of the
  [configuration](./CONFIGURATION.md#routing). If the name stands for several models,
  `routing` narrows the choice, for example to some providers. A model that it rules out
  does not answer as a fallback either.
- A body can have 8 MiB. For image edits and transcriptions it is 64 MiB, for file
  uploads what the operator permits, and for project administration 64 KiB. JSON can
  have 100,000 objects and arrays. Compressed bodies are refused.
- A client can send its own `X-Request-ID`, which the answer repeats. Several requests can have
  the same one: the IDs of answers and of their items contain it, but always differ.

### Answers

| Header | Meaning |
| --- | --- |
| `X-Request-ID` | the name of this request in logs and audit events; send it with questions |
| `X-Polaris-Resolved-Model`, `X-Polaris-Resolved-Provider` | the model that the name in the request stands for |
| `X-Polaris-Routing-Mode` | how it was found: `exact`, `alias`, `family`, `selector`, or `request_hint` |
| `X-Polaris-Fallback` | the model that answered instead, if the first one could not |
| `X-Polaris-Cache` | whether the answer comes from a [cache](./SEMANTIC_CACHE.md) |
| `X-RateLimit-Remaining` | how many requests the rate limit still allows |
| `X-Trace-ID` | the trace of this request, if it is traced |
| `Retry-After` | after how many seconds a refused request can succeed |
| `Idempotency-Replayed` | `true` if this is the stored answer to an earlier request |

Addresses in answers, such as `polaris.content_url` of a file, begin with `/v1/`.
Resolve them against the address under which you reach the gateway.

### Errors

```json
{
  "error": {
    "message": "Field 'messages[0].content' must be a string or an array of content parts.",
    "type": "invalid_request_error",
    "code": "invalid_json",
    "param": "messages[0].content"
  }
}
```

> [!TIP]
> Programs should look at the status and at `code`, which are stable. `message` is for
> people.

`details` has more about some errors, for example the reasons why no model could be
chosen.

| Status | Meaning | Common codes |
| --- | --- | --- |
| 400 | The request has a mistake, or the model cannot do what it asks for. | `invalid_json`, `capability_missing`, `max_tokens_exceeds_model_limit`, `routing_no_match` |
| 401 | The key is missing, wrong, expired, or revoked. | `missing_api_key`, `invalid_api_key` |
| 403 | The key does not permit this. | `action_not_allowed`, `model_not_allowed` |
| 404 | There is no such model, resource, or route, or it belongs to another project. | `unknown_model`, `unknown_alias`, `file_not_found`, `route_not_found` |
| 408 | The body of the request stopped arriving. | `request_body_timeout` |
| 409 | The state of the resource or the `Idempotency-Key` does not permit this. | `resource_conflict`, `job_not_ready`, `idempotency_key_reuse` |
| 410 | It existed, but not any more. | `file_expired`, `asset_expired` |
| 413, 415 | The body is too large, compressed, or of a wrong type. | `request_body_too_large`, `unsupported_mime` |
| 422 | The request means something that the chosen model cannot get. | `interaction_projection_not_supported`, `compatibility_projection_not_supported` |
| 429 | A rate limit, a quota, or a budget is used up. | `rate_limit_exceeded`, `budget_exceeded`, `provider_rate_limit`, `quota_exceeded` |
| 502 | The provider failed, or refused the credentials of the gateway. | `provider_server_error`, `provider_auth_failed`, `provider_invalid_response` |
| 503 | The gateway cannot serve this now. | `server_overloaded`, `provider_unavailable`, `provider_operation_ineligible`, `store_unavailable` |
| 504 | The provider did not answer in time. | `provider_timeout` |

An error in a stream that has begun arrives as an event. A download that fails is
broken off: discard what has arrived.

### Repeating a request

A 408, 429, 502, 503, or 504 can be temporary. Wait for `Retry-After`, or longer after
each attempt. Not everything with such a status passes by itself: `budget_exceeded`,
`quota_exceeded`, and `provider_operation_ineligible` need somebody who does something
about them. Polaris repeats calls to providers itself and tries
[fallbacks](./CONFIGURATION.md#routing), so there is no need for many attempts.

> [!IMPORTANT]
> A request that creates something must not take effect twice. Give `POST /v1/videos`,
> `/v1/files`, `/v1/service-accounts`, `/v1/api-keys`, and `/v1/budgets` an
> `Idempotency-Key`, for example a UUID, and repeat them with the same key and the same
> body. With project authentication the key is required.

| Answer to a repetition | Meaning |
| --- | --- |
| the first answer, with `Idempotency-Replayed: true` | It has been done, once. |
| 409 `idempotency_in_progress` | The first request is still running. Ask again in a second. |
| 409 `idempotency_key_reuse` | The key was used for something else. |
| 409 `idempotency_indeterminate` | The first request was interrupted, and nobody knows whether it took effect. |

If a request was refused before anything happened, its key can be used again.

## Routes

| Route | Purpose |
| --- | --- |
| `POST /v1/interactions` | [conversations](#interactions) |
| `POST /v1/chat/completions`, `/v1/responses`, `/v1/messages` | conversations in the [formats of OpenAI and Anthropic](#formats-of-openai-and-anthropic) |
| `POST /v1/tokens/count` | count the [tokens](#tokens) of a conversation |
| `POST /v1/embeddings` | [embeddings](#embeddings) |
| `POST`, `GET /v1/files`, `GET`, `DELETE /v1/files/{id}`, `GET /v1/files/{id}/content` | [files](#files) |
| `POST /v1/images/generations`, `/v1/images/edits` | [images](#images) |
| `POST /v1/videos`, `GET`, `DELETE /v1/videos/{id}`, `GET /v1/videos/{id}/content` | [videos](#videos) |
| `POST /v1/audio/speech`, `/v1/audio/transcriptions` | [speech and transcripts](#speech-and-transcripts) |
| `POST /v1/realtime/sessions`, `/v1/audio/transcriptions/stream` | [realtime sessions](#realtime-sessions) |
| `GET /v1/models`, `/v1/model-capabilities` | the models with their abilities, limits, and prices |
| `GET /v1/auth/me`, `/v1/project`, `/v1/usage` | who I am, and what my key has used |
| `/v1/service-accounts`, `/v1/api-keys`, `/v1/budgets`, `/v1/admin/…` | [administration](#administration) |
| `GET /health`, `/ready`, `/metrics` | [operation](./CONFIGURATION.md#observability); in production `/ready` and `/metrics` are only at the private address |

## Interactions

`POST /v1/interactions` is the format of Polaris itself, and the best choice for new
applications: it means the same with every provider.

```bash
curl http://127.0.0.1:8080/v1/interactions \
  -H 'Authorization: Bearer <key>' \
  -H 'Content-Type: application/json' \
  -d '{
    "protocol_version": "v1",
    "model": "default-chat",
    "instructions": [{"type": "input_text", "text": "Answer in one sentence."}],
    "input": [{
      "id": "msg_1",
      "type": "message",
      "message": {"role": "user", "content": [{"type": "input_text", "text": "Why is the sky blue?"}]}
    }],
    "output": {"modalities": ["text"]}
  }'
```

`input` is the conversation so far, as a list of items with IDs that the client chooses:

- A **message** has a role and parts: `input_text`, `input_image`, `input_audio`, and
  `input_file` from the user, `output_text` from the assistant. The `blob` of an image,
  a recording, or a file is an uploaded [file](#files) (`file`), an `https` address
  (`url`), or Base64 (`inline`).
- A **`function_call`** is what the model wants to call, and a **`function_result`**
  with the same `call_id` what came out. Polaris never calls functions itself.

[Media in requests](#media-in-requests) says more about addresses.

The items of an answer can be sent back as they are, and should be: the `provider_state`
of a call is what its provider needs to go on, for example the thought signature of Gemini
or encrypted reasoning of OpenAI. The remaining members are
`instructions`, `tools` and `tool_choice` for functions, `output.text` for JSON and JSON
schemas, `generation`, `reasoning`, and `metadata`, which Polaris keeps to itself except
for `user_id`: that goes to the provider as the identifier of your user.

`reasoning.mode: disabled` switches reasoning off. Models that always reason refuse it
with 400, from Polaris (`disabled_reasoning_not_supported`) or from their provider.

### The answer

`output` has the items of the model, and `status` says how it ended:

| `status` | Meaning |
| --- | --- |
| `completed` | The model has finished. |
| `requires_action` | It wants functions to be called. Send the results in the next request. |
| `incomplete` | It was cut off. `incomplete_details.reason` is `max_output_tokens`, `content_filter`, `invalid_function_call`, or another reason of the provider. |

A model sometimes writes arguments that are not a JSON object. Such a call has
`"arguments": null`, and the interaction is `incomplete` with the reason
`invalid_function_call`.

`usage.records` counts each kind of token once: cached tokens and reasoning have records
of their own. Quantities are texts, so that no client rounds them. If something is not
known, `completeness` is not `complete`, and `missing` names it.

### Streams

With `Accept: text/event-stream`, the answer arrives as events. The name of an event is
the `type` in its JSON.

```text
event: text.delta
data: {"protocol_version":"v1","id":"evt_000000000004","sequence":4,"type":"text.delta",…,"delta":"Hel"}
```

- `sequence` counts from 0 without gaps. `interaction.created` is the first event.
- Items and their parts are added, grow by deltas, and are completed. `item_id`,
  `output_index`, and `content_index` say where a delta belongs.
- `usage.final` is the last event but one. The last is `interaction.completed`,
  `interaction.requires_action`, `interaction.incomplete`, or `interaction.failed`. There
  is no `[DONE]`. A stream without such an event was interrupted.
- If the provider fails, an `error` comes before `interaction.failed`.
- Lines that begin with a colon keep the connection open and mean nothing.

The Go and TypeScript clients put the events together again.

### What cannot be translated

The format can say more than Polaris can do with a model today. Nothing is dropped
silently: such a request is refused with 422 `interaction_projection_not_supported`, and
`error.details.translation_plan` lists every reason with its `path` and `code`.

- `rejected` entries cannot be accepted. They are output other than text, video input,
  continuations, extensions, files at a provider, tools other than functions, the role
  `developer`, `seed`, penalties, more than four stop sequences, and `auto` for the mode
  or the effort of `reasoning`.
- `losses` can: `function_result_error_flag` (the model does not learn that a function
  failed, only what it said), `citation_history_unavailable`, and
  `reasoning_summary_unavailable`. If you can do without them, say so, and the answer
  has them as `warnings`:

```json
{"execution": {"loss": {"mode": "allow_listed", "accepted_codes": ["function_result_error_flag"]}}}
```

## Media in requests

Images, videos, recordings, and documents are given by a web address or by their content, as
a data URI or in Base64, depending on the member. Uploaded [files](#files) are named by their
ID.

- **Other addresses** are refused with 400 `media_url_not_allowed`: those of cloud storage,
  such as `s3://` and `gs://`, and those of files that were uploaded to a provider. The
  provider would read them with the rights of the operator, whose accounts all projects share.
- **Most providers** open a web address themselves. For Bedrock, Ollama, and the frames of
  Vertex AI, Polaris loads the image, only from public servers. What it loads for one request
  can have 32 MiB together (`media_too_large`).

## Formats of OpenAI and Anthropic

Existing clients can use `POST /v1/chat/completions` (OpenAI Chat Completions),
`POST /v1/responses` (OpenAI Responses), and `POST /v1/messages` (Anthropic Messages)
with **every** model. [Integration recipes](./INTEGRATION_RECIPES.md) show the settings.
The contract marks these routes as deprecated, because new applications should not depend
on the format of one provider.

Text, images, recordings, documents, functions, JSON schemas, and reasoning are
translated for the provider of the model. Whatever cannot be translated is refused with
422 `compatibility_projection_not_supported`. The `translation_plan` in the details lists
all of it at once, so nothing is lost without notice.

### What only one provider understands

If Polaris passes a request on in the format in which it came, `/v1/responses` to OpenAI
and `/v1/messages` to Anthropic, it can have some options that no other provider knows.
For other models they are refused with 422:

| Route | Options |
| --- | --- |
| `/v1/responses` | `reasoning.summary`, reasoning items with `include: ["reasoning.encrypted_content"]`, `prompt_cache_key`, `truncation: "auto"`, `parallel_tool_calls: false`, `text.verbosity`, `phase` of a message, several or other parts than text in the output of a function |
| `/v1/messages` | the header `anthropic-beta`, `cache_control`, `context_management` that clears something, thinking blocks and `thinking.display`, `top_k`, `service_tier`, `disable_parallel_tool_use`, `defer_loading`, `input_examples`, and `eager_input_streaming` of tools, `is_error`, citations and `context` of documents, search results, several or other blocks than text in the result of a tool, `clear_at` and the effort of a `system` message |

A request is translated even for its own provider, and these options are refused, if it
names an uploaded file, uses the notation of Chat Completions inside `/v1/responses`, or
if a [guardrail policy](./GUARDRAILS.md) applies to it.

### What stays refused

Everything that would leave state at the provider, or give access to it, because all
projects share its account: `store: true`, `background`, `previous_response_id`,
`conversation`, `prompt`, `thread`, `container`, the tools that a provider runs itself, and
IDs and [addresses](#media-in-requests) of files at a provider. Also `n` above 1, `logprobs`, penalties, `logit_bias`,
compactions, and unknown members. Values that change nothing, such as `n: 1` or
`store: false`, are accepted.

### Differences that clients notice

- **IDs of files** are those of Polaris (`pl_file_…`).
- **Functions:** arguments that are not a JSON object are passed on as the model wrote
  them in Chat Completions and Responses, and as `{"_raw_arguments": "…"}` in Messages.
  They can be sent back. A text of the model after a call belongs to the same turn, and
  other providers get it in front of the call.
- **`extra_content` of a tool call** in Chat Completions is what `provider_state` is in
  [interactions](#interactions): the thought signature of Gemini or encrypted reasoning of
  OpenAI. Send it back with the call. Responses and Messages have no place for it. There,
  a Gemini model still works, and an OpenAI model forgets its reasoning of the turn
  before. Claude keeps its reasoning between calls only in requests to `/v1/messages`.
- **Instructions in the middle of a conversation** (`system` messages) keep their place at
  OpenAI, at providers with the same format, at Ollama, and at Anthropic for requests to
  `/v1/messages`. Everywhere else, all instructions stand in front of the conversation.
- **The user of your application** can be named as `user`, `safety_identifier`, or
  `metadata.user_id`. No other metadata leaves Polaris.
- **`stream_options.include_usage`** is on unless a request switches it off.
- **`max_tokens`** is required by Messages, as at Anthropic. `anthropic-version` is not
  read: Polaris uses `2023-06-01`.
- **Chat Completions streams** send the `finish_reason` in a chunk of its own, after the
  last piece of the text or the call.

## Tokens

`POST /v1/tokens/count` takes `messages` in the notation of Chat Completions or an
`input` as in Responses, and `tools`. OpenAI, Anthropic, and Google count for their
models. For others, for conversations with files, and under a guardrail policy the answer
is an estimate; `source` says which.

## Embeddings

```bash
curl http://127.0.0.1:8080/v1/embeddings \
  -H 'Authorization: Bearer <key>' \
  -H 'Content-Type: application/json' \
  -d '{"model": "openai/text-embedding-3-small", "input": ["alpha", "beta"]}'
```

`input` is a text or a list of texts. Lists of token numbers are refused; with
LangChain's `OpenAIEmbeddings`, set `check_embedding_ctx_length=False`. Equal requests
can be answered from the [cache](./SEMANTIC_CACHE.md).

## Files

```bash
curl http://127.0.0.1:8080/v1/files \
  -H 'Authorization: Bearer <key>' \
  -H 'Idempotency-Key: 7fc719b7-50ce-4a6b-8b37-b8e3a71dcdf2' \
  -F 'purpose=user_data' \
  -F 'file=@report.pdf;type=application/pdf'
```

Conversations can then name the file by its ID. Polaris gives the provider a copy the
first time a model needs it, and does not turn documents into text itself. If the
operator permits it, a JSON body with a `url` makes Polaris download the file, only from
public `https` addresses.

- **Who can read it:** every key of the project with the action `file:read`. Use a
  project of its own for files that others must not see. In evaluation modes without
  projects, all keys share the files.
- **Its type** must be one that the operator allows. The declared type counts if the
  content can be of it.
- **Repetitions:** the `Idempotency-Key` stands for the request as it was sent. A file at
  an address is not downloaded again, even if it has changed there.
- **Downloads:** `GET /v1/files/{id}/content` returns the content. `Content-Digest` and
  `ETag` have its SHA-256, with which a client can check what it got. The address in
  `polaris.content_url` has a token besides, and works only for a few minutes and with the
  key that asked for it.
- **Deletion:** nobody can use the file from then on. The copies in the object store and
  at providers are deleted soon after. The same happens when the file expires.
- **Lists** are ordered from the newest to the oldest. `after` takes the ID of the last
  file of the page before.

429 `file_quota_exceeded` means that the project has too many files or bytes, and
`file_staging_capacity_exceeded` that too many uploads are running.

## Images

`POST /v1/images/generations` takes JSON with a `prompt`, and `POST /v1/images/edits` a
form with an `image` and optionally a `mask`:

```bash
curl http://127.0.0.1:8080/v1/images/edits \
  -H 'Authorization: Bearer <key>' \
  -F 'model=default-image' \
  -F 'prompt=Make it night.' \
  -F 'image=@photo.png'
```

Images can be PNG, JPEG, or WebP, a mask only PNG. `n` is at most 10. Sizes and qualities
depend on the model; one that lacks an option refuses it with `<option>_not_supported` or
`unsupported_image_size`.

`response_format` is `url`, the default, or `b64_json`. Many models return the image
itself instead of an address. Then `url` contains a data URI (`data:image/png;base64,…`).

## Videos

Making a video takes minutes. The request starts a job:

```bash
curl http://127.0.0.1:8080/v1/videos \
  -H 'Authorization: Bearer <key>' \
  -H 'Idempotency-Key: 7fc719b7-50ce-4a6b-8b37-b8e3a71dcdf2' \
  -H 'Content-Type: application/json' \
  -d '{"model": "google-vertex/veo-3.1-generate-001", "prompt": "Ocean at dawn", "duration": 4}'
```

Ask `GET /v1/videos/{job_id}` until the `status` is final, and download the video from
`result.download_url`. A job can be looked up for seven days, but some providers delete
the video earlier.

| `status` | Meaning |
| --- | --- |
| `queued`, `processing` | not finished yet |
| `completed` | The video can be downloaded. |
| `failed`, `canceled` | There is no video. `error` says why. |
| `indeterminate` | The answer of the provider was lost, so nobody knows whether it makes a video. This does not change any more, and the job is charged. |

If the provider refuses the job, `POST` answers with its error. Nothing is charged then, and
the `Idempotency-Key` can be used again. `DELETE` cancels a job if the provider can do that.

## Speech and transcripts

`POST /v1/audio/speech` answers with the recording itself. `POST
/v1/audio/transcriptions` takes a form with the recording as `file`:

```bash
curl http://127.0.0.1:8080/v1/audio/transcriptions \
  -H 'Authorization: Bearer <key>' \
  -F 'model=default-transcription' \
  -F 'response_format=json' \
  -F 'file=@meeting.mp3'
```

`response_format` is `json`, `text`, `srt`, or `vtt`. Captions need a model that reports
when something was said; others refuse them with `response_format_not_supported`.

## Realtime sessions

A realtime session needs two steps. `POST /v1/realtime/sessions`, or
`POST /v1/audio/transcriptions/stream` for a transcript only, checks the request and
answers with a `websocket_url` and a `client_secret`. Then a client opens the socket, with
`Authorization: Bearer <client_secret>`, before `expires_at`. The client can be a device
that must not know the API key.

```mermaid
sequenceDiagram
    participant S as Your server
    participant C as Client
    participant G as Polaris
    participant P as Provider
    S->>G: POST /v1/realtime/sessions with the API key
    G-->>S: websocket_url and client_secret
    S-->>C: websocket_url and client_secret
    C->>G: WebSocket with the client_secret
    G->>P: Session with the key of the provider
    loop each turn
        C->>G: Audio or text, then response.create
        P-->>G: Answer
        G-->>C: Events of the answer
    end
```

- **With project authentication** a secret works once. Further attempts get 401
  `session_not_found`. In evaluation modes it works until it expires.
- **Browsers** cannot send the header with their `WebSocket`, so a web page needs a
  server in between. Never put the secret into an address.
- **Turns:** a client sends audio or text and then `response.create`. With project
  authentication, `turn_detection.mode` has to be `manual`: with `server_vad` the model
  answers by itself, and Polaris could not keep to the budget.
- **Costs:** the session reserves the price of one answer. Before the next one begins,
  the one before is paid, so `response.create` can fail with `budget_exceeded`. The
  session goes on, and the client can try again later.
- **Errors** are events of the type `error`. If one belongs to an event of the client,
  `error.event_id` names it.

The [AsyncAPI document](https://github.com/JiaCheng2004/Polaris/blob/main/spec/asyncapi/polaris.v1.yaml)
has all events, the limits of a session, and the codes with which the gateway closes the
socket.

## Administration

These routes belong to project authentication and need `project:admin`, except for
`GET /v1/project`. [Authentication](./AUTHENTICATION.md) explains service accounts, keys,
and actions, with examples.

- Every request concerns the project of its key. What belongs to another project is not
  found.
- Creations need an `Idempotency-Key`. The answer to `POST /v1/api-keys` is the only one
  that has the key itself. A repetition returns it again; until its time is over, the
  answer is stored encrypted.
- Lists of accounts, keys, and audit events have pages: send `next_cursor` as `cursor`,
  with the same filters, as long as `has_more` is true.
- Amounts of money are texts with whole nano-USD, because JavaScript cannot hold all
  such numbers. `"1000000000"` is 1 USD.
- A budget has a `version`. Send the one that you have seen as `expected_version` to
  change or archive the budget. 409 `resource_conflict` means that somebody else was
  faster. The window of a budget cannot be changed: create a new budget and archive the
  old one.
- A project can have 100 active accounts, 100 active keys, and 8 active budgets.

`GET /v1/admin/usage` adds up requests, tokens, and costs. `group_by` divides them, for
example by `day`, `model`, `provider`, or `status`, and `key_id` restricts them to one key.
Usage appears a few seconds after a request. `GET /v1/admin/audit-events` lists who changed
what.

Without project authentication, `/v1/budgets`, `/v1/projects`, `/v1/virtual_keys`,
`/v1/policies`, `/v1/keys`, `/v1/tools`, `/v1/toolsets`, and `/v1/mcp/bindings` belong to
the [evaluation modes](./AUTHENTICATION.md#evaluation-modes), and `/mcp` to
[MCP](./MCP.md). They are for trying things out, not a stable part of the API.

## Changes

`/v1` is the version of the protocol, not of the program. Before 1.0, a minor release can
change it. The [changelog](https://github.com/JiaCheng2004/Polaris/blob/main/CHANGELOG.md)
names every such change.
