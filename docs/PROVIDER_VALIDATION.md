# Provider validation

An adapter that compiles and passes its tests has shown that it does what its author
expected of a provider. Whether the provider agrees shows only a request to the real API.
This page explains how to make these requests, and how to turn the result into something
that a production gateway accepts as evidence.

> [!IMPORTANT]
> v0.1.0 was released without these checks, so all its manifests are `quarantined`: the
> adapters are tested with imitations of the providers, and nothing in this repository
> proves that they work with your account today.
> [Providers](./PROVIDERS.md#runtime-gate) explains what that means for a production gateway.

## Without credentials

```bash
make test
make contracts
go run ./cmd/polaris --config ./config/polaris.yaml --verify-models
```

The tests of the adapters cover requests and answers, broken and oversized answers,
cancellation, timeouts and the translation of errors. None of them calls a provider.
`--verify-models` lists the models, and says for which of them there are credentials.

## With credentials

```bash
export OPENAI_API_KEY=...
make live-smoke
```

This starts a gateway with an empty SQLite database, and asks every model that has an alias
in `config/routing/live-smoke.yaml` for everything that it can do according to the catalog.
The names of the variables are in `config/providers`. The `.env` file of the Compose stacks
is not read. Google Vertex uses the application default credentials.

> [!WARNING]
> This costs money, and leaves videos and files at the provider. Use an account of its own
> with a spending limit, and never run it for pull requests of strangers.

| Check | What has to happen | Feature in the manifest |
| --- | --- | --- |
| `text` | The model says the word that it is asked for. | `text` |
| `stream` | The same word arrives in a stream that ends with a reason and the usage. | `streaming` |
| `function` | The model calls a function, and uses the result. | `function_calling` |
| `json` | The answer is JSON in the wanted form. | `json_mode` |
| `reasoning` | The model computes something with a low effort. | `reasoning` |
| `image` | The model names the color of a picture. | `vision` |
| `pdf` | The model finds a word in a PDF file. | `pdf_input` |
| `document` | The model finds a word in a text file. | `document_input` |
| embeddings | The answer has a vector. | `embedding` |
| images | The answer has an image. | `text_to_image` |
| videos | The provider takes the job and reports its status. | `text_to_video`, `job_poll` |
| audio | One model speaks a sentence, and another one writes it down. | `full_duplex_audio`, `speech_to_text`, `text_to_speech` |

For conversations, the checks use `/v1/chat/completions`. They do not cover the other three
formats, image edits, uploaded files, and the counting of tokens yet, so try these yourself.

At the end, the gateway must have recorded the usage. `make load-check` waits until videos
are complete, and downloads them: see [Load testing](./LOAD_TESTING.md).

| Variable | Meaning |
| --- | --- |
| `POLARIS_LIVE_SMOKE_STRICT=1` | Missing credentials are a failure. Without it, the checks are skipped. |
| `POLARIS_LIVE_SMOKE_INCLUDE_OPT_IN=1` | Also test the providers that the catalog marks as `opt_in`. |
| `POLARIS_LIVE_SMOKE_PROVIDER_GROQ=1` | Also test this one of them. |
| `POLARIS_LIVE_SMOKE_CONFIG` | Another configuration, whose aliases are tested instead. |

A skipped check proves nothing. The output says why it was skipped. To run a part, name it:

```bash
POLARIS_LIVE_SMOKE=1 go test -count=1 -v -run 'TestLiveSmoke/anthropic-chat' ./tests/e2e
```

## Recording the result

A certificate belongs to one operation of one provider, and names the models that were
tested. [The format](https://github.com/JiaCheng2004/Polaris/blob/main/internal/provider/manifest/FORMAT.md)
lists what it needs. Keep for every check:

- the commit of Polaris, and the version of the provider's API,
- the operation, the exact model, and the features that were used,
- the region and kind of account, if the provider makes a difference,
- the time in UTC, the result, and the provider's request ID.

Leave out credentials, texts of customers, and answers of the provider that contain them.

The gateway loads an operation as `certified` only if all evidence is there, has the stated
checksum, and is younger than `provider_manifests.max_evidence_age`. If any of it is missing
or too old, the operation is `quarantined`, and the log says why. Evidence for one provider
says nothing about another one, even if both use the same adapter code.

Put an operation back into quarantine when the provider changes it, when a check fails, or
when a security problem is found.

## When a check fails

Find out first which of these it is:

- The credentials are wrong, or the account may not use the model (502
  `provider_auth_failed`, 502 `provider_model_unavailable`, 429 `quota_exceeded`).
- The provider is overloaded or down (429 `provider_rate_limit`, 502
  `provider_server_error`, 504 `provider_timeout`). Try again later.
- The provider has changed its API, or the adapter has a defect. Then a test with an
  imitation of the answer comes first, and the repair second.

The access log has the provider's own message in the field `upstream`. Never weaken a check
to make it pass.
