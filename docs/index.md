# Polaris

![Polaris: one API, one key, many AI providers](./assets/banner.svg)

Polaris is a self-hosted gateway between applications and AI providers. Applications use
one API and one key. Polaris holds the keys of the providers, chooses the model, keeps
every project within its budget, and records what each request has cost.

> [!IMPORTANT]
> This documentation belongs to **v0.1.0, the first release**. Its adapters for the providers
> have been tested against imitations only. The [project status](./PROJECT_STATUS.md) has the
> details, and the [product scope](./PRODUCT_SCOPE.md) says what Polaris leaves to others.

The [quick start](https://github.com/JiaCheng2004/Polaris/blob/main/README.md#quick-start) runs a first gateway
within minutes.

## For applications

<div class="grid cards" markdown>

- **[API reference](./API_REFERENCE.md)**

    Requests, answers, streams, files, and errors

- **[Integration recipes](./INTEGRATION_RECIPES.md)**

    The SDKs of OpenAI and Anthropic, Claude Code, and Ollama

- **[Clients](https://github.com/JiaCheng2004/Polaris/blob/main/README.md#clients)**

    Libraries for Go and TypeScript, with examples

- **[MCP](./MCP.md)**

    Tools for agents, as a preview

</div>

## For operators

<div class="grid cards" markdown>

- **[Configuration](./CONFIGURATION.md)**

    Every setting, for evaluation and for production

- **[Authentication](./AUTHENTICATION.md)**

    Projects, keys, and roles

- **[Providers](./PROVIDERS.md)**

    What each one can do, and which risks you have to accept

- **[Prices, costs and budgets](./PRICING.md)**

    How a request gets its price, and what happens without one

- **[Guardrails](./GUARDRAILS.md)** and **[response caches](./SEMANTIC_CACHE.md)**

    What Polaris does with the text of requests and answers

- **[Console](./CONSOLE.md)**

    Usage, budgets, and keys in the browser

</div>

[Verify a release](./RELEASE_RUNBOOK.md#verify-a-release) before you install it.

## For contributors

<div class="grid cards" markdown>

- **[Contributing](./CONTRIBUTING.md)**

    Set up, test, and what belongs into one change

- **[Adding a provider](./ADDING_PROVIDER.md)**

    From the first file to the certificate

- **[Architecture](./ARCHITECTURE.md)** and its **[decision records](./adr/README.md)**

    How it is built, and why

- **[Provider validation](./PROVIDER_VALIDATION.md)** and **[load testing](./LOAD_TESTING.md)**

    Tests with real providers, and with many requests

</div>

The [release runbook](./RELEASE_RUNBOOK.md) describes how a version gets out.
