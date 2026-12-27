# MCP

Polaris can offer tools to clients that speak the
[Model Context Protocol](https://modelcontextprotocol.io): tools that it executes itself, and
those of other MCP servers, whose credentials then stay with Polaris.

> [!WARNING]
> This is a preview for the evaluation modes. Tools and bindings do not belong to projects of
> the production control plane yet, so the production profile refuses `mcp.enabled` and
> `tools.enabled`.

```mermaid
flowchart LR
    client["MCP client"] -- "/mcp with a<br/>key of Polaris" --> polaris["Polaris"]
    polaris --> own["Tools that<br/>Polaris executes"]
    polaris -- "credentials of<br/>the binding" --> servers["Other<br/>MCP servers"]
```

## Trying it out

This configuration needs nothing but the binary. Save it as `polaris.yaml`:

```yaml
version: 3
runtime:
  server: { host: 127.0.0.1, port: 8080 }
  auth:
    mode: virtual_keys
    bootstrap_admin_key_hash: ${POLARIS_BOOTSTRAP_ADMIN_KEY_HASH}
  store: { driver: sqlite, dsn: polaris.db }
  control_plane: { enabled: true }
  tools: { enabled: true }
  mcp: { enabled: true }
```

Make a key for the administrator and start Polaris with its hash:

```bash
ADMIN_KEY="$(openssl rand -hex 32)"
export POLARIS_BOOTSTRAP_ADMIN_KEY_HASH="sha256:$(printf %s "$ADMIN_KEY" | shasum -a 256 | cut -d' ' -f1)"
polaris --config polaris.yaml &
```

Create a tool, a toolset with it, a binding that offers the toolset, and a key that may use
them:

```bash
URL=http://127.0.0.1:8080
admin() {
  curl --silent --show-error --fail-with-body "$URL$1" -H "Authorization: Bearer $ADMIN_KEY" --json "$2"
}
project=$(admin /v1/projects '{"name":"demo"}' | jq -r .id)
tool=$(admin /v1/tools '{"name":"add","description":"Adds two numbers.","implementation":"math.add"}' | jq -r .id)
toolset=$(admin /v1/toolsets "{\"name\":\"calculator\",\"tool_ids\":[\"$tool\"]}" | jq -r .id)
binding=$(admin /v1/mcp/bindings "{\"name\":\"calculator\",\"kind\":\"local_toolset\",\"toolset_id\":\"$toolset\"}" | jq -r .id)
key=$(admin /v1/virtual_keys "{\"project_id\":\"$project\",\"name\":\"agent\",\"allowed_toolsets\":[\"*\"],\"allowed_mcp_bindings\":[\"*\"]}" | jq -r .key)
```

Call the tool:

```bash
curl "$URL/mcp/$binding" -H "Authorization: Bearer $key" \
  --json '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add","arguments":{"a":2,"b":3}}}'
```

```json
{"jsonrpc":"2.0","id":1,"result":{"resultType":"complete","content":[{"type":"text","text":"5"}],"structuredContent":{"sum":5},"isError":false,"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"polaris","version":"0.1.0"}}}}
```

An MCP client needs the address `http://127.0.0.1:8080/mcp` and the header
`Authorization: Bearer <key>`.

## Endpoints

| Endpoint | Offers |
| --- | --- |
| `POST /mcp` | the tools of all bindings that the key may use |
| `POST /mcp/{binding_id}` | one binding |
| `GET`, `DELETE /mcp/{binding_id}`, and paths below it | the same requests to the server behind an `upstream_proxy` binding |

A plain `GET` on `/mcp` or on a binding of Polaris's own tools describes the endpoint. These two
have no streams and no sessions: a `GET` for `text/event-stream` and a `DELETE` are answered
with 405, as the protocol wants it.

**One address for everything.** `/mcp` lists the tools of all bindings under the names
`<binding ID>_<tool>`, for example `mcp_79104e16c9ae_add`. It asks all servers at the same time
and waits five seconds at most. Servers that do not answer are missing from the list; their
bindings are named in `_meta["polaris/incomplete"]`, and the reason stands in the log.

## Bindings

A binding connects a name with tools. Administrators create it with `POST /v1/mcp/bindings`. It
cannot be changed or deleted in this release.

**`local_toolset`** offers a toolset. Polaris executes its tools itself: `echo`, `time.now` and
`math.add` are built in, and there is no way to add code at run time. A tool that fails answers
with a result whose `isError` is true. A result of more than 1 MiB is replaced by such an error.

**`upstream_proxy`** passes requests on to another MCP server:

```json
{
  "name": "tickets",
  "kind": "upstream_proxy",
  "upstream_url": "https://mcp.example.com/mcp",
  "headers": {"Authorization": "Bearer secret-of-the-server"}
}
```

- The server gets the `headers` of the binding and never the credentials of the caller. They are
  not shown again; answers say `headers_configured` instead.
- Only administrators can create bindings, so the address may also be a private one. It must not
  contain credentials, a query or a fragment.
- Of the caller's headers, Polaris passes on those of the protocol, `Accept`, `Content-Type` and
  `Last-Event-Id`; of the server's, those of the protocol, `Content-Type`, `Cache-Control`,
  `Retry-After` and `X-Accel-Buffering`.
- Answers are passed on as they arrive, streams and sessions included.
- The server has a minute to begin its answer, also behind `/mcp`. After that it may take as long as
  the [limits for a request](./CONFIGURATION.md#limits-for-a-request) permit, if it reports progress.
- Redirects are not followed (502 `provider_redirect_rejected`), because they would take the
  credentials elsewhere. Credentials that the server refuses are a 502 `provider_auth_failed`, not
  a 401, which clients would take for a problem with their own key.

Through its own binding, a server can do all that the protocol allows. Through `/mcp`, only its
tools are available, and only if it needs no session and does not ask the user for input.

## Who may use what

Every request needs an API key, or an OAuth token if you [set that up](#oauth). A key has to name
the bindings that it may use in `allowed_mcp_bindings`, and for a `local_toolset` also the toolset
in `allowed_toolsets`. `*` stands for all of them. The policies of the project have to permit them,
too. With `static` or `multi-user` as [`auth.mode`](./AUTHENTICATION.md#evaluation-modes), keys
have no such lists, and only administrators may use bindings.

Requests that name an `Origin` come from a web page. They are refused with 403
`mcp_origin_not_allowed` unless [CORS](./CONFIGURATION.md) is on and lists the page. The default
lists of headers contain those of the protocol. If you replace them, keep `Mcp-Method`, `Mcp-Name`,
`Mcp-Protocol-Version`, `Mcp-Session-Id` and `Last-Event-ID` in `allowed_headers`, and
`Mcp-Session-Id` and `WWW-Authenticate` in `exposed_headers`.

> [!CAUTION]
> Do not trust tools blindly. Their descriptions and results are text that a model reads, and
> they can contain instructions. Authentication says who is calling. It does not say that a
> person agrees to what a tool does: asking for that is the task of the application.

### OAuth

Polaris can be an OAuth 2.1 resource server for its MCP endpoints. This has no effect on `/v1`.

```yaml
runtime:
  mcp:
    enabled: true
    auth: [oauth] # or [api_key, oauth] for both
    oauth:
      resource_uri: https://gateway.example.com/mcp
      authorization_servers:
        - https://issuer.example.com
      jwks_cache_ttl: 1h
```

Clients find the authorization servers at `/.well-known/oauth-protected-resource`, whose address
stands in the `WWW-Authenticate` header of a 401. For a binding, `/mcp/<binding_id>` comes after it.

- An access token has to be a JWT with `kid`, `sub` and `exp`, signed with RS256, RS384, RS512,
  ES256, ES384 or ES512. `iss` must be exactly one of `authorization_servers`.
- `aud` has to be the `resource_uri`. A client that calls `/mcp/<binding_id>` asks for a token for
  that address instead (`https://gateway.example.com/mcp/<binding_id>`), which is good for this
  binding only. Your authorization server has to know the addresses that your clients use.
- Both addresses need HTTPS, except on the local machine.
- The claim `scope` says what the token permits: `mcp` everything, `mcp:binding:<id>` one binding
  and `mcp:toolset:<id>` one toolset. Clients are told to ask for `mcp`, so your authorization
  server has to know that scope. A token that permits no binding is refused with 403
  `insufficient_scope`.
- The keys of the issuer are remembered for `jwks_cache_ttl`. If it cannot be reached after that,
  they are good for at most 15 minutes more.
- Every user has a rate limit of their own. The access log names them in `key_id`, as
  `oauth:<iss>#<sub>`.

## Protocol

Polaris speaks the revision **2026-07-28**, in which every request stands for itself, and serves
clients of 2025-11-25, 2025-06-18 and 2025-03-26, which begin with `initialize`. With servers
behind `/mcp` it uses the latest revision that both sides know.

- The methods are `tools/list` and `tools/call`, and `server/discover`, or `initialize` and `ping`
  in the older revisions. Prompts, resources, subscriptions and requests for user input exist only
  behind the binding of a server that offers them.
- Answers of `/mcp` are always JSON, never streams.
- A tool list may be remembered for 30 seconds. This is also how long Polaris remembers the lists
  of other servers, unless they ask for less.
- Requests may have 8 MiB. Batches are not supported.
- If a server cannot list its tools for a moment, calls to them go on. A tool that breaks the rules
  of the protocol, for example with an input schema that is not one for an object, is left out of
  the list and named in the log.
- A server can ask for arguments to be repeated in headers (`x-mcp-header`). Polaris does this for
  the servers behind `/mcp`. It does not compare such headers of its own callers with the
  arguments, because it does not use them.
- A tool call is never repeated, because nobody knows whether the first one had an effect.

Problems with a message are answered as errors of JSON-RPC: `-32602` for a tool that does not
exist or parameters that make no sense, `-32020` for headers that contradict the message, `-32022`
for a revision that Polaris does not know, `-32603` for a failure inside, whose reason stands in the
log. What the gateway refuses before it reads the message (keys, permissions, limits) has the
[error format](./API_REFERENCE.md) of the rest of the API:

| Status | Code | Meaning |
| --- | --- | --- |
| 401 | `invalid_api_key`, `invalid_token`, `missing_token` | who is calling is unknown |
| 403 | `mcp_binding_not_allowed`, `toolset_not_allowed` | the key does not name the binding or its toolset |
| 403 | `binding_disabled` | the binding is switched off |
| 404 | `binding_not_found` | there is no such binding |
| 404 | `mcp_disabled`, `tools_disabled` | `mcp.enabled` or `tools.enabled` is off |
| 400 | `invalid_binding_path` | the path contains characters that are not passed on |
| 502, 504 | `provider_…` | the server behind the binding failed |

## Watching it

- Metrics: `polaris_mcp_requests_total` by operation (`mcp_aggregate`, `mcp_binding`) and status
  (`ok`, `error`, `forbidden`), and `polaris_tool_invocations_total`.
- Traces: a span for the endpoint, the server behind it and each tool that Polaris executes.
- Audit events: `tool.created`, `toolset.created`, `mcp_binding.created`.
- MCP requests appear in the access log but not in usage reports, because they cost nothing.
