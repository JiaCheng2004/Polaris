# Contributing

Thank you for improving Polaris. Small changes with a clear reason and a test are the
easiest to accept.

| You want to | Start with |
| --- | --- |
| correct an error | a pull request with a test that fails without the correction |
| add a function, or change a design | an [issue](https://github.com/JiaCheng2004/Polaris/issues/new/choose), before you write code |
| add a provider | [Adding a provider](./ADDING_PROVIDER.md) |
| report a vulnerability | a [private report](https://github.com/JiaCheng2004/Polaris/blob/main/SECURITY.md), never an issue |

The [Code of Conduct](https://github.com/JiaCheng2004/Polaris/blob/main/CODE_OF_CONDUCT.md)
and [Governance](https://github.com/JiaCheng2004/Polaris/blob/main/GOVERNANCE.md) apply.

## Set up

You need Go, Node, and Python in the versions of `.tool-versions`, and Docker for some
checks. `make toolchain-check` compares them.

```bash
git clone https://github.com/JiaCheng2004/Polaris.git
cd Polaris
make run
```

This starts a gateway for evaluation at `http://127.0.0.1:8080`. `./scripts/stack.sh up dev`
starts the production configuration with all its services.

> [!TIP]
> No test needs the key of a provider. Export one, such as `OPENAI_API_KEY`, only if you want
> real answers from your gateway.

## Commands

`make help` lists them. The usual ones:

| Command | What it does | Needs |
| --- | --- | --- |
| `make test` | all tests with the race detector | Go |
| `make lint` | style, format, layers, and security of the Go code | Go |
| `make fmt` | formats the Go code | Go |
| `make contracts` | checks the API documents, the configuration, and the generated SDK types | Go, Node |
| `make integration` | tests with PostgreSQL, Valkey, and S3 | Docker |
| `make check` | all checks that start no server | Go, Node, Python |
| `make verify` | everything that a release has to pass, which takes long | all of them |

The workflows run the same targets, so what passes here passes there. The scripts behind the
targets are in `scripts/ci`, and `scripts/tool.sh` has the versions of the Go tools.

The tests that need a server skip themselves in `make test`. To run them against servers of
your own, set `POLARIS_TEST_POSTGRES_DSN`, `POLARIS_TEST_REDIS_URL`, and
`POLARIS_TEST_S3_ENDPOINT`.

## Where things are

| Place | Content |
| --- | --- |
| `spec`, `schema` | the contracts: HTTP, WebSocket events, configuration |
| `cmd/polaris`, `internal` | the gateway; [Architecture](./ARCHITECTURE.md#packages) describes the packages |
| `pkg/client`, `sdk/typescript` | the clients |
| `web/console` | the administrative console |
| `config`, `deployments` | configurations, images, and Compose stacks |
| `tests/contract` | tests that hold the documents, the configurations, and the code together |
| `tests/integration` | tests with real servers |
| `tests/e2e` | live checks and load checks, which cost money |

If two sources contradict each other, this is their order: the contracts in `spec`, the JSON
Schema of the configuration, [Architecture](./ARCHITECTURE.md), the
[decision records](./adr/README.md), and [Product scope](./PRODUCT_SCOPE.md). Then correct the
wrong one, in the same change.

## What belongs into one change

- **The API:** the contract, the code, both clients, [the reference](./API_REFERENCE.md), and
  the changelog. After a change to the OpenAPI document, run `npm run generate` in
  `sdk/typescript`. The tests of the gateway compare every request and answer with the
  contract.
- **The configuration:** the Go types, the JSON Schema, the examples, and
  [the page about it](./CONFIGURATION.md). An unknown setting is an error.
- **The database:** a new file in `internal/durable/schema/migrations`. Never change one that
  has been released. Migrations only go forward, and the gateways of the previous version
  have to work until they are replaced.
- **A provider:** see [Adding a provider](./ADDING_PROVIDER.md).
- **A new component, a queue for example:** a [decision record](./adr/README.md).

## Code

- Money is an integer number of nano-USD, never a floating-point number.
- Everything that changes belongs to a project, and the project comes from the caller's key,
  not from the request.
- PostgreSQL decides. The cache may be lost at any time.
- What Polaris cannot do is refused, not ignored.
- A comment explains why, not what: rules about security, concurrency, formats, and data.
- A finding of the linter that is wrong gets a comment with its reason, for example
  `//nolint:gosec // the operator names the file`.

## Tests

Test what can go wrong: malformed and oversized input, callers who hang up, two requests at
the same time, a crash between two steps. A corrected defect gets a test that fails without
the correction. No test calls a real provider, except for the live checks.

Examples in the documents are tested, too: `curl` commands against the contract, YAML with the
loader of the configuration, and links.

## Pull requests

- Commit messages and titles look like `gateway: refuse files of other projects`.
- Say what users notice, and what operators have to do.
- Leave out changes that do not belong to the topic.
- No attribution to assistants or tools, in commits, pull requests, and files.
