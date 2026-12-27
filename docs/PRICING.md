# Prices, costs and budgets

Polaris computes what every request costs from a table of prices. Hard budgets, usage
reports and cost-based routing all use that number.

> [!NOTE]
> The number is as good as the table. The invoice of the provider decides what you pay.

## The price table

The binary contains prices for all models of the bundled catalog. A file of your own can
replace entries or add new ones:

```yaml
runtime:
  pricing:
    file: ./pricing.yaml          # optional
    reload_interval_seconds: 30   # how often to look for changes; 0 = never
    fail_on_missing: true         # refuse models without a price
```

The path is relative to the directory in which Polaris runs. An entry in your file replaces
the **whole** bundled entry of that model, so copy the rates that you want to keep. A changed
file is loaded without a restart. If it has a mistake,
Polaris logs the error and goes on with the prices that it has.

Production refuses to start if a model lacks a rate for something that it is used for.

### Format

```yaml
version: 1
models:
  example/chat-model:
    currency: USD
    source: https://provider.example/pricing
    effective_from: 2026-12-01
    pricing:
      input_per_mtok: 1.25
      output_per_mtok: 5.00
      cache_read_per_mtok: 0.25
```

The key is `provider/model`. A `*` at the end matches the rest of the name, such as
`ollama/*`, and the longest match wins. `source`, `effective_from`, `effective_until` and `notes`
are for people: discovery shows them, and they do not select an entry.

| Rate | Unit |
| --- | --- |
| `input_per_mtok`, `output_per_mtok` | million tokens |
| `output_reasoning_per_mtok` | million reasoning tokens |
| `cache_read_per_mtok`, `cache_write_5m_per_mtok`, `cache_write_1h_per_mtok` | million prompt tokens read from or written to the cache of the provider |
| `input_image_token_per_mtok`, `output_image_token_per_mtok` | million image tokens |
| `input_audio_token_per_mtok`, `cached_audio_token_per_mtok`, `output_audio_token_per_mtok` | million audio tokens |
| `input_per_audio_second`, `output_per_audio_second` | second |
| `output_per_video_second`, `output_per_video_second_with_audio` | second |
| `input_per_character` | character |
| `output_per_image` | image |
| `per_call` | request |

> [!IMPORTANT]
> A rate of 0 means free. A rate that is missing means unknown. The difference matters: a
> request with an unknown part costs at least everything that it had reserved, and its record
> has the cost source `partial` instead of `table`.

### How a cost is computed

- Tokens of a special kind without a rate of their own cost as much as ordinary ones: cached
  tokens as input, reasoning as output, image tokens as input, cached audio as audio.
- If the provider reports tokens for images or audio and there is a rate for them, the tokens
  count. Otherwise the images or seconds do.
- OpenAI keeps cache writes for 30 minutes or 12 hours. Their rates and counts are under the
  names of the shorter (`5m`) and the longer (`1h`) lifetime.

### Prices that depend on something

Long prompts can cost more. Then the entry has bands instead of `pricing`, and each includes
its upper limit:

```yaml
version: 1
models:
  example/long-context-model:
    currency: USD
    tiered_pricing:
      - range: [0, 200000]
        input_per_mtok: 1.00
        output_per_mtok: 4.00
      - range: [200000, 0] # 0 = no limit
        input_per_mtok: 2.00
        output_per_mtok: 6.00
```

Three more maps change the rates, in this order. They can set rates or multiply all of them:

```yaml
version: 1
models:
  example/video-model:
    currency: USD
    pricing:
      output_per_video_second: 0.20
    resolutions: # of a video
      4k: { output_per_video_second: 0.40 }
    tiers: # batch, flex, priority or standard
      priority: { multiplier: 2 }
    deployments: # any name
      eu: { multiplier: 1.1 }
```

The resolution comes from the request. The tier and the deployment belong to the connection,
because they depend on your contract:

```yaml
version: 3
providers:
  anthropic:
    billing:
      tier: priority
      deployment: us
    credentials:
      api_key: ${ANTHROPIC_API_KEY}
    models:
      use: [claude-sonnet-5-6]
```

Polaris refuses the configuration if the price table does not know the tier or deployment of a
model. These settings only choose a price. They do not change what is sent to the provider.

## Hard budgets

A hard budget limits what a project spends per day, per month, or altogether, in UTC. It is
created through `POST /v1/budgets` or in the console. Amounts are integers in nano-USD
(1 USD = 1,000,000,000), written as strings in JSON, because JavaScript cannot hold them
exactly.

Before a provider is called, the request reserves what it can cost at most. Afterwards it is
charged what it did cost. [Architecture](./ARCHITECTURE.md#money) has the exact rules, also for
requests that fail.

```mermaid
flowchart LR
    request["Request"] --> room{"Is there room<br/>in every budget?"}
    room -- no --> refused["429 budget_exceeded,<br/>no provider is called"]
    room -- yes --> reserve["Reserve the<br/>highest cost"] --> ask["Call the<br/>provider"] --> settle["Charge the real cost,<br/>free the rest"]
```

Most requests have a known maximum: the prompt, the longest answer that the request allows,
and every model that may take over. So a small `max_tokens` reserves less, and lets more
requests run side by side. For the others, the configuration says what to reserve:

```yaml
runtime:
  control_plane:
    admission:
      default_reservation_nanos: 1000000000 # 1 USD
      operation_reservations:
        videos: 5000000000
        voice: 200000000
      hold_duration: 30m
```

| Operation | Endpoints |
| --- | --- |
| `interactions`, `chat_completions`, `responses`, `messages` | the four formats for conversations, if they contain images, audio or files |
| `images` | image generation and edits without a price per image |
| `voice` | speech and transcription; the length of a recording is not known beforehand |
| `videos` | videos without a price per second |
| `realtime` | sessions of models without a complete price |
| `embeddings` | embeddings without a price |

Choose amounts that the most expensive request will not exceed. A reservation that is too high
blocks other requests until the first one ends, and one that is too low lets a project exceed
its budget by the difference. `hold_duration` says when a reservation of a crashed process ends.
It has to be at least a minute longer than `reliability.attempt_budget.request_deadline`.

- A request that finds no room gets 429 `budget_exceeded`.
- Free models reserve nothing. Hits in a cache cost nothing.
- Uploading files to Polaris costs nothing. What a provider charges for storing them is not
  counted.

**Realtime sessions** reserve the highest cost of one answer. Before each further answer, the
gateway charges what the earlier ones have cost. If there is no room left, the session stays
open and the client gets an error event `budget_exceeded`. Sessions for streaming
transcription are charged their whole reservation, because the providers report no usage.

The evaluation modes have simpler budgets, in dollars or numbers of requests. They are checked
against past usage, so parallel requests can exceed them.

## What the costs do not contain

- Fees for hosted tools, such as a price per web search. The bundled entries list them under
  `additional_units` for information.
- What a provider charges for storing files, or for keeping a cache.
- Discounts, minimum charges and taxes of your contract.

## Usage records

Every record says where its token counts come from (`provider_reported`, `estimated`,
`unavailable`) and its cost (`table`, `partial`, `missing`, `cache_hit`).
`GET /v1/admin/usage?group_by=cost_source` shows how much of the usage was priced completely.

## Changing the bundled prices

1. Take the rates from the price page of the provider, and put its address into `source`.
2. Change the file in `internal/pricing/data`, and set `effective_from`.
3. Run `make config-check`. It checks that every model in the catalog and in the shipped
   configurations has the rates that production needs.
