# Administration console

The console is a web page for one gateway: its models, usage, budgets, keys, and audit
events, and a playground for requests. It is optional. Everything it does goes through the
public [API](./API_REFERENCE.md), with the permissions of the key that you enter.

![The overview page of the console with sample data: requests, tokens, cost, and error rate of the last 14 days, and the most expensive models](./assets/console-overview-light.png)

It does not replace monitoring. Use [metrics and traces](./CONFIGURATION.md#observability)
for long periods and for alerts.

## Trying it out

With the development stack:

```bash
COMPOSE_PROFILES=console ./scripts/stack.sh up dev
./scripts/stack.sh bootstrap dev
```

Open <http://localhost:5173>, enter `http://localhost:8080`, and use the key from
`tmp/bootstrap/project-admin.json`.

## Serving it

Releases do not contain the console, so build it from the source of the **same version** as
the gateway. There are three ways:

| Command | Result |
| --- | --- |
| `make build-console` | `bin/polaris` with the console in it |
| `docker build --file deployments/Dockerfile --target console --tag polaris:console .` | an image of the gateway with the console in it |
| `docker build --file web/console/Dockerfile --tag polaris-console .` | an image with only the console, on port 8080 |

A gateway with the console in it serves it with `--console`, at an address of its own.
`--console-addr` changes that; without it, the console listens on port 8081 of **all**
addresses:

```bash
./bin/polaris --console --console-addr 127.0.0.1:8081
```

Both images run without root and with a read-only file system.

> [!CAUTION]
> Without `--console-addr`, everybody in your network can open the console. They cannot do
> anything without a key, but nobody except administrators should reach it.

## Connecting

The console needs the public address of the gateway and a key. The browser calls the gateway
directly, so the gateway must allow the origin of the console:

```yaml
runtime:
  server:
    cors:
      allowed_origins: ["https://console.example.com"]
```

Without this, the console says that the gateway cannot be reached, because the browser hides
the answer. The [other defaults of CORS](./CONFIGURATION.md#web-pages) are right for it.

| Key | Pages |
| --- | --- |
| none, with `auth.mode: none` | Overview, Providers, Models, Playground, Settings |
| with `project:read` | also Project |
| with `project:admin` | also Usage & Cost, Audit Log, Service Accounts, API Keys, Hard Budgets |

The playground sends real requests, so its key also needs `interaction:create`, and its answers
cost money. The [evaluation modes](./AUTHENTICATION.md#evaluation-modes) have no projects to
manage; their virtual keys and policies are not in the console.

Hard budgets, for example, look like this, here in the dark theme and with sample data:

![The page for hard budgets: three budgets with their limit, window, and what is spent, held, and remaining](./assets/console-budgets-dark.png)

## Security

- The key stays in the memory of the page. Reloading, closing, or disconnecting forgets it,
  and so does the first answer that refuses it. Only the address of the gateway and the theme
  are stored in the browser.
- Whoever controls the browser can still read the key. Use a browser profile without
  extensions, and a key with an expiry date.
- Serve the console and the gateway over HTTPS, and let only administrators reach the console.
- Never point it at the private address for `/ready` and metrics.
- Both ways of serving it send a content security policy and forbid other pages to embed it.
  If you serve the files yourself, copy the headers from `web/console/nginx.conf`.

[`web/console`](https://github.com/JiaCheng2004/Polaris/tree/main/web/console) explains how to
change the console.
