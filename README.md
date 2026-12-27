<div align="center">

<img src="./docs/assets/banner.svg" alt="Polaris: one API, one key, many AI providers" width="100%">

[![Release](https://img.shields.io/github/v/release/JiaCheng2004/Polaris?style=flat-square&color=1f64ae&label=release)](https://github.com/JiaCheng2004/Polaris/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/JiaCheng2004/Polaris/ci.yml?branch=main&style=flat-square&label=CI)](https://github.com/JiaCheng2004/Polaris/actions/workflows/ci.yml)
[![npm](https://img.shields.io/npm/v/%40jiacheng2004%2Fpolaris?style=flat-square&color=1f64ae)](https://www.npmjs.com/package/@jiacheng2004/polaris)
[![Go reference](https://img.shields.io/badge/go-reference-00ADD8?style=flat-square&logo=go&logoColor=white)](https://pkg.go.dev/github.com/JiaCheng2004/Polaris/pkg/client)
[![License](https://img.shields.io/badge/license-Apache--2.0-F97316?style=flat-square)](./LICENSE)

[Quick start](#quick-start) · [Features](#what-it-does) · [Providers](#providers) · [Production](#production) · [Documentation](https://jiacheng2004.github.io/Polaris/) · [中文](./README.zh-CN.md)

</div>

Polaris is a self-hosted gateway between your applications and AI providers. Your applications
use one API and one key. Polaris holds the keys of the providers, chooses the model, falls back
to another one if it fails, keeps every project within its budget, and records what each request
has cost.

```mermaid
flowchart LR
    apps["Your applications:<br/>new code, SDKs of OpenAI<br/>and Anthropic, Claude Code"]
    subgraph polaris [Polaris]
        direction TB
        key["Check the key"] --> rails["Apply the guardrails"]
        rails --> money["Reserve the cost"]
        money --> ask["Ask a model or its fallback"]
        ask --> book["Book the real cost"]
    end
    providers["17 AI providers:<br/>OpenAI, Anthropic, Google,<br/>Mistral, Ollama, and more"]
    apps -- "one API,<br/>one key" --> polaris
    polaris -- "the key of<br/>the provider" --> providers
```

> [!IMPORTANT]
> **v0.1.0 is the first release.** The gateway, its contracts, and its clients are complete and
> tested. The providers are not proven yet: their adapters have been tested against imitations,
> and nobody has recorded a run of this version against the real APIs. Try the models that you
> need with your own keys first. A production gateway refuses all providers until you
> [accept this](./docs/PROVIDERS.md#runtime-gate). [Project status](./docs/PROJECT_STATUS.md)
> says exactly what has been tested.

## What it does

| Feature | What you get |
| --- | --- |
| **One API** | Conversations, embeddings, images, videos, speech, transcripts, realtime audio, and files, from 17 [providers](#providers) |
| **Existing clients** | The SDKs of OpenAI and Anthropic, and Claude Code, need only [another address and key](./docs/INTEGRATION_RECIPES.md) |
| **Nothing lost silently** | If a model or a format cannot express what a request asks for, Polaris refuses it and lists everything that does not fit |
| **Hard budgets** | PostgreSQL reserves the cost before a provider is called, so a limit also holds with many parallel requests and several gateways |
| **Projects** | Each one has its own keys, permissions, budgets, files, reports, and audit trail |
| **Reliability** | Fallbacks, circuit breakers, load shedding, and one limit for all attempts of a request. A request that already had an effect is not repeated |
| **[Guardrails](./docs/GUARDRAILS.md)** | Report, mask, or block personal data, credentials, listed words, and prompt injection |
| **Operation** | Prometheus metrics, OpenTelemetry traces, structured logs, reload without a restart, and an optional [console](./docs/CONSOLE.md) |

Polaris is not an agent framework, a knowledge base, or a host for models. The
[product scope](./docs/PRODUCT_SCOPE.md) draws the line.

## Quick start

You need a key of OpenAI or Anthropic. Start a gateway in one of three ways:

**With Docker**

```bash
export OPENAI_API_KEY='<key>' # or ANTHROPIC_API_KEY
docker run --rm -p 127.0.0.1:8080:8080 -e OPENAI_API_KEY -e ANTHROPIC_API_KEY \
  ghcr.io/jiacheng2004/polaris:0.1.0
```

**With the program**, here for a Mac with Apple silicon. The
[release](https://github.com/JiaCheng2004/Polaris/releases) also has archives for Linux, for
Macs with Intel processors, and for Windows.

```bash
mkdir polaris && cd polaris
curl -L https://github.com/JiaCheng2004/Polaris/releases/download/v0.1.0/polaris_0.1.0_darwin_arm64.tar.gz | tar -xz
OPENAI_API_KEY='<key>' ./polaris
```

**From the source**, with Go 1.27

```bash
git clone https://github.com/JiaCheng2004/Polaris.git && cd Polaris
OPENAI_API_KEY='<key>' make run
```

All three start a gateway at `http://127.0.0.1:8080` with SQLite and without authentication. It
is for trying things out on your own computer, not for a network. Ask it something:

```bash
curl http://127.0.0.1:8080/v1/interactions \
  -H 'Content-Type: application/json' \
  -d '{
    "protocol_version": "v1",
    "model": "default-chat",
    "input": [{
      "id": "message_1",
      "type": "message",
      "message": {"role": "user", "content": [{"type": "input_text", "text": "Say hello."}]}
    }],
    "output": {"modalities": ["text"], "text": {"format": "text"}}
  }'
```

`default-chat` is an alias for a model of OpenAI. With a key of Anthropic, use
`anthropic/claude-sonnet-5-6`. `GET /v1/models` lists all models, and with the header
`Accept: text/event-stream` the answer arrives piece by piece.

Or keep the client that you have. Here, the SDK of OpenAI talks to Claude:

```python
from openai import OpenAI

client = OpenAI(base_url="http://127.0.0.1:8080/v1", api_key="unused")  # this gateway asks for none
answer = client.chat.completions.create(
    model="anthropic/claude-sonnet-5-6",
    messages=[{"role": "user", "content": "Say hello."}],
)
print(answer.choices[0].message.content)
```

### Projects, keys, and budgets

These need more services. In a clone of the repository, copy `.env.example` to `.env` and write
the keys of your providers into it. Then start the development stack, which runs the production
configuration with PostgreSQL, Valkey, S3, Prometheus, Grafana, and here also the console:

```bash
COMPOSE_PROFILES=console ./scripts/stack.sh up dev
./scripts/stack.sh bootstrap dev
```

The second command creates a project and writes its first API key to
`tmp/bootstrap/project-admin.json`. Use it to open the console at `http://localhost:5173`:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/console-overview-dark.png">
  <img src="./docs/assets/console-overview-light.png" alt="The overview page of the console with sample data: requests, tokens, cost, and error rate of the last 14 days, and the most expensive models">
</picture>

<p align="center"><sub>The console, with sample data</sub></p>

## Providers

| Function | Providers |
| --- | --- |
| Conversations | OpenAI, Anthropic, Google Gemini, xAI, DeepSeek, Mistral, Groq, Together, Fireworks, OpenRouter, NVIDIA NIM, Amazon Bedrock, Qwen, ByteDance, and local models with Ollama |
| Embeddings | OpenAI, Google Gemini, Amazon Bedrock, NVIDIA NIM |
| Images | OpenAI, Google Gemini, ByteDance, Qwen |
| Videos | Google Vertex AI, ByteDance, Replicate |
| Speech | ByteDance |
| Transcripts | OpenAI, ByteDance |
| Realtime audio | OpenAI, ByteDance |

[Providers](./docs/PROVIDERS.md) has the credentials, the peculiarities, and what each one is
allowed to do in production.

## Production

```mermaid
flowchart LR
    apps["Applications"] --> tls["Proxy with TLS"] --> polaris["Polaris,<br/>one or more"] --> providers["AI providers"]
    polaris --> pg[("PostgreSQL<br/>everything that<br/>has to be right")]
    polaris --> valkey[("Valkey<br/>rate limits<br/>and cache")]
    polaris --> s3[("S3<br/>contents<br/>of files")]
```

1. Copy [`config/polaris.example.yaml`](./config/polaris.example.yaml) and adapt it.
   [Configuration](./docs/CONFIGURATION.md) explains every setting.
2. Create the tables in PostgreSQL 16 or later with `polaris --migrate`, then the first project
   with [`polaris --bootstrap-project-admin`](./docs/AUTHENTICATION.md#the-first-administrator).
3. Decide [which providers and features](./docs/PROVIDERS.md#runtime-gate) you accept without a
   certificate.
4. Put a proxy with TLS in front of the public address. Readiness and metrics have a private
   address of their own.

> [!TIP]
> Every archive and image is signed, and built by a public workflow from the tagged source.
> [Verify a release](./docs/RELEASE_RUNBOOK.md#verify-a-release) before you install it.

## Clients

| For | Get it with |
| --- | --- |
| [TypeScript](./sdk/typescript/README.md), in Node.js and browsers | `npm install @jiacheng2004/polaris` |
| [Go](https://pkg.go.dev/github.com/JiaCheng2004/Polaris/pkg/client) | `go get github.com/JiaCheng2004/Polaris/pkg/client@v0.1.0` |
| Python and everything else | the SDKs of OpenAI and Anthropic, with [another address](./docs/INTEGRATION_RECIPES.md) |

[`examples`](./examples/README.md) contains small programs for curl, Go, and TypeScript.

## Documentation

The [website](https://jiacheng2004.github.io/Polaris/) has all pages with a search.

| Page | Answers |
| --- | --- |
| [API reference](./docs/API_REFERENCE.md), [OpenAPI](./spec/openapi/polaris.v1.yaml), [AsyncAPI](./spec/asyncapi/polaris.v1.yaml) | How do requests, answers, and events look? |
| [Integration recipes](./docs/INTEGRATION_RECIPES.md) | How do I use existing SDKs, Claude Code, or Ollama with it? |
| [Configuration](./docs/CONFIGURATION.md), [Authentication](./docs/AUTHENTICATION.md) | How do I set it up, and who may do what? |
| [Providers](./docs/PROVIDERS.md), [Pricing](./docs/PRICING.md) | What can each provider do, and what does it cost? |
| [Architecture](./docs/ARCHITECTURE.md), [Decision records](./docs/adr/README.md) | How is it built, and why? |
| [Changelog](./CHANGELOG.md), [Project status](./docs/PROJECT_STATUS.md) | What is new, and what is known not to work? |
| [Contributing](./docs/CONTRIBUTING.md) | How do I change it? |

## Help and license

[Support](./SUPPORT.md) says where to ask. Please report vulnerabilities privately, as the
[security policy](./SECURITY.md) describes.

Polaris is licensed under [Apache-2.0](./LICENSE). [`NOTICE`](./NOTICE) and
[`LICENSES`](./LICENSES) name the works of others in it.
