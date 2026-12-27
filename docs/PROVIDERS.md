# Providers

An adapter translates between Polaris and the API of one provider. That an adapter exists
means that its code is complete and tested against recorded and simulated answers.

> [!IMPORTANT]
> It does not mean that somebody has verified the adapter against the real API lately. For that,
> Polaris has [manifests](#runtime-gate), and in v0.1.0 none of them is certified.

## What is there

| Provider | Name | Serves | Credentials | Tier |
| --- | --- | --- | --- | --- |
| OpenAI | `openai` | chat, embeddings, images, transcription, realtime audio, files | `OPENAI_API_KEY` | core |
| Anthropic | `anthropic` | chat, files | `ANTHROPIC_API_KEY` | core |
| Google Gemini API | `google` | chat, embeddings, images, files | `GOOGLE_API_KEY` | core |
| xAI | `xai` | chat | `XAI_API_KEY` | core |
| DeepSeek | `deepseek` | chat | `DEEPSEEK_API_KEY` | core |
| ByteDance Volcengine | `bytedance` | chat, images, video, speech, transcription, realtime audio | `VOLCENGINE_…` | core |
| Amazon Bedrock | `bedrock` | chat, embeddings | `AWS_BEDROCK_…` | experimental |
| Google Vertex AI | `google-vertex` | video | service account or ambient credentials | experimental |
| Fireworks | `fireworks` | chat | `FIREWORKS_API_KEY` | experimental |
| Groq | `groq` | chat | `GROQ_API_KEY` | experimental |
| Mistral | `mistral` | chat | `MISTRAL_API_KEY` | experimental |
| NVIDIA NIM | `nvidia` | chat, embeddings | `NVIDIA_API_KEY` | experimental |
| Ollama | `ollama` | chat with local models | none | experimental |
| OpenRouter | `openrouter` | chat | `OPENROUTER_API_KEY` | experimental |
| Qwen Model Studio | `qwen` | chat, images, files | `DASHSCOPE_API_KEY` | experimental |
| Replicate | `replicate` | video | `REPLICATE_API_KEY` | experimental |
| Together | `together` | chat | `TOGETHER_API_KEY` | experimental |

"Files" means that Polaris can pass an uploaded file on to the provider. Speech comes from
ByteDance only, because OpenAI ends its speech models in January 2027.

## Setting one up

The files in [`config/providers`](https://github.com/JiaCheng2004/Polaris/tree/main/config/providers)
have a tested address, sensible limits and current models. Import the ones that you want and set
their variables. A provider without credentials is switched off with a warning.

```yaml
version: 3
imports:
  - ./providers/anthropic.yaml
providers:
  anthropic:
    transport:
      timeout: 180s # changes only this setting
```

The bundled catalog knows the limits, prices and abilities of the models. For a model that it
does not know, say them yourself:

```yaml
version: 3
providers:
  openrouter:
    credentials:
      api_key: ${OPENROUTER_API_KEY}
    models:
      use: [example/new-model]
      overrides:
        example/new-model:
          modality: chat
          capabilities: [streaming, function_calling]
          context_window: 200000
          max_output_tokens: 32000
```

It also needs an entry in the [price table](./PRICING.md) as long as `fail_on_missing` is on.

- `transport.timeout` limits one call. For a stream, or the transfer of a file, it limits the
  time until the provider begins to answer. The whole request has a
  [deadline](./CONFIGURATION.md) of its own.
- `transport.retry.max_attempts` counts the first attempt too. Polaris repeats only calls that
  cannot have an effect twice.
- `transport.base_url` decides who gets your prompts and your key. Production accepts only
  `https`.
- A server of your own with the Chat Completions format, such as vLLM, can take the place of a
  provider of that kind. Set the `base_url` of `nvidia`, for example, and describe its models.
- [Configuration](./CONFIGURATION.md) explains how to replace credentials without breaking
  video jobs and sessions that are still running.

## Good to know

**Reasoning effort.** Models know different levels. Polaris asks for the strongest one that the
model has and that is not above the wish, or else for its weakest: `max` becomes `medium` for
Grok 4.3, and `minimal` becomes `low` for Gemini 4. A model that Polaris does not know gets the
levels that are usual for its provider.

**Reasoning can be switched off** (`none`, or `mode: disabled`) only where the model offers that.
For others Polaris answers 400 `disabled_reasoning_not_supported`, or passes on the refusal of the
provider.

**Images by address.** Bedrock, Ollama and Vertex AI want the image itself, so Polaris loads it:
up to 4 MiB each for Bedrock and 20 MiB for the others, and 32 MiB for all images of a request.

**Citations** of a document exist only with Claude. Other providers refuse `citations: true` with
400 `citations_not_supported`.

**OpenAI**

- Conversations with tools, audio, files other than PDF, or the effort `max` use the Responses
  API, all others Chat Completions. A server that takes OpenAI's place through `base_url` needs
  both for that. Responses has no stop sequences, so `stop` is refused there.
- GPT-6.2 does not accept `temperature` and `top_p`. Leave them out for the other current
  models, too.
- Captions (`srt`, `vtt`) need `whisper-1`, because the newer transcription models report no
  times.

**Anthropic**

- Claude Opus 5.6 and Claude Fable 5.2 are not available to organizations with zero data
  retention. Use Claude Opus 5.5 there.
- JSON output needs a schema (`json_schema`). The current models think as much as they find
  necessary: set an effort, not a budget of tokens.
- Agents should use `/v1/messages`. Only there does Claude keep its reasoning between the
  steps of a tool loop. In the other formats it starts over after each result.

**Google Gemini**

- From Gemini 3.6 on, the models ignore `temperature` and `top_p`, and a conversation must not
  end with a message of the assistant.
- Images come one per request and have no quality or style setting. Google offers aspect ratios
  and resolutions instead of exact sizes, so for `1536x1024` Polaris asks for `3:2`.

**Google Vertex AI** serves Veo. A running video cannot be cancelled. Without
`credentials_file`, the credentials of the environment are used (ADC).

**Amazon Bedrock**

- Bedrock compiles a new JSON schema before the first answer, which can take 90 seconds, so
  keep the timeout at 120 seconds or more. Every object in the schema needs
  `additionalProperties: false`.
- In many regions, models are only available through an inference profile, such as
  `us.amazon.nova-pro-v1:0`.

**Replicate** has a different set of inputs for each model. Polaris reads it first, and refuses
settings that the model does not have.

**Ollama** gives a model far less context than it supports, unless `OLLAMA_CONTEXT_LENGTH` on the
Ollama server says otherwise. A conversation that does not fit is refused, because Polaris does
not let Ollama cut off its beginning. The server has no authentication, so keep it on a private
network.

**xAI** accepts `strict` for tools without enforcing it. It charges a fee for requests that break
its rules and does not report it, so in Polaris such a request costs nothing.

**Qwen** passes files on only if `transport.files_base_url` is set. It has to belong to the same
region as `base_url`, and works with `qwen-long` and `qwen-doc-turbo`.

## Runtime gate

Production does not call a provider because an adapter exists. It asks the manifest of the
provider: is this operation, for this model and with these features, good enough for the policy
of this gateway?

```yaml
runtime:
  provider_manifests:
    enabled: true
    directory: ./config/provider-manifests
    max_evidence_age: 2160h
    allow_quarantined: false
    allow_preview: false
    allow_experimental: false
```

An operation is **certified** if somebody has tested it against the real API, and the evidence
is complete and recent. It is **quarantined** otherwise. The state is checked for every request,
so a certificate that expires has an effect at once.

```mermaid
flowchart LR
    request["Request"] --> declared{"Declared in<br/>a manifest?"}
    declared -- yes --> certified{"Certified?"}
    certified -- no --> accepted{"Risk<br/>accepted?"}
    certified -- yes --> ask["Ask the<br/>provider"]
    accepted -- yes --> ask
    declared -- no --> refused["503<br/>ineligible"]
    accepted -- no --> refused
```

All manifests of this release are quarantined, and their upstream APIs count as `preview`. So a
production gateway with the default settings answers every request with 503
`provider_operation_ineligible`. To use it, you have to accept that risk:

| Setting | Accepts |
| --- | --- |
| `allow_quarantined`, `allow_preview` | operations without evidence. Every provider needs both today. |
| `allow_experimental` | also the providers of the tier `experimental` |
| `allow_deprecated` | operations that the provider is going to end; never in production |
| `allow_faithful_emulation` | features that Polaris builds from others |

**The manifests also list the features of each operation, and today only the basic ones:** text
and streaming, embeddings, images from text or an image, speech, transcription, realtime audio, and
video from text. A production gateway refuses the rest with the reason `feature_missing`: tools,
images and files in conversations, JSON output, reasoning, and the additional settings of images,
video and audio.

If you need them, keep manifests of your own:

1. Copy `config/provider-manifests` and point `directory` at the copy.
2. Test the features that you need with your account.
3. Add them to the operations, for example
   `{"feature": "function_calling", "mode": "native"}`.

[The format](https://github.com/JiaCheng2004/Polaris/blob/main/internal/provider/manifest/FORMAT.md)
has the details, and the refusal names the missing features. The evaluation modes work without
manifests.

## Checking

```bash
polaris --config ./config/polaris.yaml --verify-models
```

shows all models, aliases and selectors, and what each request for them would use. It calls no
provider. [Provider validation](./PROVIDER_VALIDATION.md) explains how to test against the real
APIs, and [Adding a provider](./ADDING_PROVIDER.md) how to write an adapter.
