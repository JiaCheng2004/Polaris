# Integration recipes

How to point existing clients at Polaris, and how to run a model of your own behind it.
The examples expect the gateway at `http://127.0.0.1:8080` and a key of Polaris, never
one of a provider, in `POLARIS_API_KEY`.

> [!TIP]
> A new application should use the format of Polaris, `/v1/interactions`. There are
> clients for [Go](https://github.com/JiaCheng2004/Polaris/tree/main/pkg/client) and
> [TypeScript](https://github.com/JiaCheng2004/Polaris/tree/main/sdk/typescript).

| You have | You change |
| --- | --- |
| [an SDK of OpenAI](#openais-sdks) | `base_url` and `api_key` |
| [an SDK of Anthropic](#anthropics-sdks) | `base_url` and `auth_token` |
| [Claude Code](#claude-code) | four environment variables |
| [a model in Ollama](#a-local-model-with-ollama) | nothing: Polaris gets a small configuration |

## OpenAI's SDKs

```python
import os

from openai import OpenAI

client = OpenAI(base_url="http://127.0.0.1:8080/v1", api_key=os.environ["POLARIS_API_KEY"])

answer = client.chat.completions.create(
    model="default-chat",
    messages=[{"role": "user", "content": "Say hello."}],
)
print(answer.choices[0].message.content)
```

`model` takes every model and alias of the gateway, such as `anthropic/claude-opus-5-6`.
Tools that cannot be changed usually read `OPENAI_BASE_URL` and `OPENAI_API_KEY`.

The SDKs for Python and TypeScript work with chat completions and responses, including
streams, functions, the tool runner, and JSON schemas, and with embeddings, images,
transcriptions, files, and the list of models. There are no routes for a single model
(`models.retrieve`), batches, vector stores, or moderation.

Uploads with the key of a project need an `Idempotency-Key`:

```python
import uuid

with open("report.pdf", "rb") as report:
    file = client.files.create(
        file=report,
        purpose="user_data",
        extra_headers={"Idempotency-Key": str(uuid.uuid4())},
    )

answer = client.chat.completions.create(
    model="default-chat",
    messages=[{"role": "user", "content": [
        {"type": "text", "text": "Summarize this report."},
        {"type": "file", "file": {"file_id": file.id}},
    ]}],
)
```

## Anthropic's SDKs

```python
import os

from anthropic import Anthropic

client = Anthropic(base_url="http://127.0.0.1:8080", auth_token=os.environ["POLARIS_API_KEY"])

message = client.messages.create(
    model="anthropic/claude-opus-5-6",
    max_tokens=1024,
    messages=[{"role": "user", "content": "Say hello."}],
)
print(message.content[0].text)
```

The address ends without `/v1` here. The key belongs into `auth_token` or
`ANTHROPIC_AUTH_TOKEN`: Polaris reads the header `Authorization`, and older versions of
the SDK send an `api_key` in another one.

Messages, streams, tools, the tool runner, and JSON schemas work with the models of
every provider. Some options, such as marks for the cache,
[need a Claude model](./API_REFERENCE.md#what-only-one-provider-understands). There is
no route for `count_tokens` and batches; [`/v1/tokens/count`](./API_REFERENCE.md#tokens)
counts tokens.

## Claude Code

```bash
export ANTHROPIC_BASE_URL=http://127.0.0.1:8080
export ANTHROPIC_AUTH_TOKEN="$POLARIS_API_KEY"
export ANTHROPIC_MODEL=anthropic/claude-opus-5-6
export ANTHROPIC_DEFAULT_HAIKU_MODEL=anthropic/claude-haiku-5-5
claude
```

- It needs Claude models, because it uses what other providers do not understand.
- In production, the provider manifests have to
  [admit functions](./PROVIDERS.md#runtime-gate).
- With a hard budget, every request reserves the price of the longest answer that the
  model can give. `CLAUDE_CODE_MAX_OUTPUT_TOKENS` lowers that.

## A local model with Ollama

Start Ollama and load a model:

```bash
ollama serve
ollama pull gemma4
```

Save this as `config/ollama.yaml`:

```yaml
version: 3
imports:
  - ./providers/ollama.yaml

runtime:
  server:
    host: 127.0.0.1
  auth:
    mode: none
  store:
    driver: sqlite
    dsn: ./polaris.db
  cache:
    driver: memory

routing:
  aliases:
    default-chat: ollama/gemma4
```

Then start the gateway and ask the model:

```bash
go run ./cmd/polaris --config ./config/ollama.yaml
```

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model": "default-chat", "messages": [{"role": "user", "content": "Say hello."}]}'
```

> [!WARNING]
> Nobody needs a key for this gateway, so it must stay on your own machine.
> [Authentication](./AUTHENTICATION.md) describes the other modes.
