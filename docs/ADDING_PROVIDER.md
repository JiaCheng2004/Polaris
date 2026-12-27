# Adding a provider

Polaris supports operations, not providers: "chat with this API" is something that can be
reviewed, tested, and verified. Propose one at a time.

## Before you write code

- The function is in the [product scope](./PRODUCT_SCOPE.md), and an existing route can
  express it. There are no routes for a single provider.
- You have read the current documentation of the provider: addresses, authentication,
  limits, the format of streams and errors, and what it charges for. Keep the links. The
  catalog and the price table name them.

## With OpenAI's chat format

If the API follows Chat Completions, the adapter is one entry in
`internal/provider/compatible/providers.go`:

```go
{Slug: "example", Name: "Example", BaseURL: "https://api.example.com/v1"},
```

| Member | Set it if |
| --- | --- |
| `Efforts` | the API knows only some levels of reasoning. Others become the nearest one below. |
| `NoReasoning` | the API accepts the effort `none` |
| `AdjustRequest` | requests have to be different in some way, with a link to the documentation |
| `Embeddings` | the API also has OpenAI's embeddings |

Name a model for `providers_test.go` beside it, which tests every entry in the same way.

## With an API of its own

1. Create the package `internal/provider/<name>`. For everything that it serves, it has one
   type for an interface of `internal/modality`, such as `ChatAdapter` or `EmbedAdapter`.
2. Connect it in `internal/provider/families.go`.

The package may use `internal/modality`, `internal/apierror`, `internal/transport`, and what
is in `internal/provider/common`. It must not import the gateway, and `make lint` checks
that. These rules keep adapters predictable:

- **Requests** go through a client of `internal/transport`. It limits sizes and times, does
  not follow redirects, counts attempts, and keeps credentials out of errors and logs.
- **Refuse what the API cannot do** before the call, with
  `apierror.InvalidRequest("<field>_not_supported", …)`. Never drop something silently.
- **Errors** of the provider go through `apierror.ProviderAPIError`, which decides what a
  client may see and whether a fallback may answer. An answer that makes no sense is
  `apierror.InvalidResponse`.
- **Usage** is what the provider reports: `prompt_tokens` with everything read from a cache,
  `completion_tokens` with reasoning. Without a report, leave it empty and do not guess.
- **IDs** are those of the provider. If it has none for an answer, leave it empty, and the
  gateway makes one. If it has none for a function call, take `chattools.NewCallID()`.
- **Finish reasons** are `stop`, `length`, `tool_calls`, and `content_filter`. Pass an unknown
  one on as it is: the gateway then treats the answer as incomplete.
- **Streams** end when the context ends, and close the body. An error on the way is the
  last chunk. Only the first piece of a function call has its ID and name.
- **State** that your provider needs back with a function call, such as encrypted
  reasoning, belongs in the call's `ExtraContent`, below the name of the provider. Clients
  send it back, maybe to another provider, so ignore what you do not know.
- **Repeats:** set `transport.WithRetryable()` only for calls that may take effect twice.
- **Files:** `Materialize` returns the handle also beside an error if the provider has stored
  the file. Otherwise nobody would delete it.

## What belongs to it

The tests tell you about most of what is missing.

| File | Content |
| --- | --- |
| `internal/provider/catalog/models.yaml` | the models with their abilities and limits, the page that says so, and the day on which you read it |
| `internal/pricing/data/<name>.yaml` | the [prices](./PRICING.md), with their page |
| `config/providers/<name>.yaml` | connection and models. Import it in `config/polaris.example.yaml` and `config/polaris.live-smoke.yaml`, and give its models an alias in `config/routing/live-smoke.yaml`. |
| `.env.example`, `deployments/providers.env` | the names of its variables |
| `config/provider-manifests/<name>.manifest.json` | its operations, [quarantined](./PROVIDERS.md#runtime-gate). Count them in `internal/provider/manifest/loader_test.go`. |
| `docs/PROVIDERS.md` | a line in the table, and whatever is good to know |
| `CHANGELOG.md` | what users can do now |

## Tests

Adapters are tested against an `httptest.Server`, never against the real API. Look at the
tests of another provider and cover

- the exact request: method, path, headers, and body,
- answers and streams, also cut into small pieces,
- answers that are malformed, cut off, empty, or too large,
- error statuses, errors inside a 200, `Retry-After`, and a caller who hangs up,
- every ability that the catalog or the manifest names.

Then try the real API with your own key:

```bash
POLARIS_LIVE_SMOKE_PROVIDER_EXAMPLE=1 make live-smoke
```

> [!NOTE]
> Passing this does not make an operation certified.
> [Provider validation](./PROVIDER_VALIDATION.md) says what does.
