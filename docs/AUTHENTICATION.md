# Authentication and permissions

Every request to `/v1` carries a key. The key tells Polaris who calls and for which
project, and the permissions of the key decide what the caller may do. Nothing in the
body or the address of a request can change that.

## Projects

Production knows only one mode:

```yaml
runtime:
  deployment:
    profile: production
    environment: prod
  auth:
    mode: project
    api_keys:
      active_pepper_id: primary
      peppers:
        primary: ${POLARIS_API_KEY_PEPPER}
```

```mermaid
flowchart LR
    organization["Organization"] --> project["Project"] --> membership["Membership"] --> account["Service account"] --> key["API key"]
```

Clients send the key as a bearer token:

```http
Authorization: Bearer plr_prod_<id>_<secret>
```

> [!IMPORTANT]
> Polaris shows a key once, when it creates it. Put it into your secret manager right away.

The database keeps the ID, which is not a
secret, and a salted HMAC-SHA-256 of the secret. The HMAC is keyed with the **pepper**, at
least 32 bytes that only the configuration has, so a copy of the database is not enough to
test guesses. Every request looks the key up in PostgreSQL. A key that was revoked is
refused from the next request on.

### Permissions

A service account has a list of actions. Its keys have the same ones or fewer.

| Action | What it permits |
| --- | --- |
| `interaction:create` | conversations in all formats, token counting |
| `embedding:create` | embeddings |
| `media:create` | images, speech, transcription, videos |
| `realtime:create` | realtime and streaming transcription sessions |
| `file:read` | listing and downloading the files of the project |
| `file:write` | uploading and deleting them |
| `project:read` | model lists, usage of the own key, the project itself |
| `tool:invoke` | tools and MCP, which exist only for evaluation |
| `project:admin` | **everything**, including service accounts, keys, budgets, reports and the audit trail |

A key without the needed action gets 403 `action_not_allowed`. A resource of another project
looks as if it did not exist. **Roles** are labels for your own bookkeeping: Polaris stores
them and shows them, but does not derive permissions from them.

`GET /v1/auth/me` shows the caller its own organization, project, actions and roles.

### The first administrator

There is no way to sign up. The first key comes from the command line, on a database that
has its schema:

```bash
./bin/polaris --config ./config/production.local.yaml --migrate

./bin/polaris --config ./config/production.local.yaml \
  --bootstrap-project-admin \
  --organization-slug acme --organization-name 'Acme Corporation' \
  --project-slug platform --project-name 'AI Platform' \
  --principal-name 'Polaris administrator' \
  --bootstrap-output ./polaris-bootstrap.json
```

The command creates an organization, a project, a service account with all permissions, and
its first key, in one transaction. Before that it writes the file, which only its owner can
read. The file contains the key, and the command never prints it.

If something fails on the way, repeat the command with the same file and the same names. It
finishes what is missing, and never creates a second administrator. Keep the pepper until it
has succeeded. Afterwards move the key into your secret manager and delete the file.

In the development stack, `./scripts/stack.sh bootstrap dev` does the same.

### More projects, and lost keys

With another file, the same command also

- **creates further projects**, in the same organization or in a new one. They share the
  configuration of the gateway and its provider accounts. Keys, budgets, files, and reports
  belong to one project each.
- **adds an administrator** to a project that exists, for example because its last key is
  lost. Use the slugs and names of the project. Then revoke the account that is no longer
  needed.

No request can do this, only somebody who has the pepper and access to the database. The
audit trail of the project shows the new account and its key, with `"source": "command_line"`.

### Closing a project

There is no request or command for this yet, only this statement for the database:

```sql
UPDATE projects SET state = 'archived', archived_at = now(), version = version + 1
WHERE slug = 'platform'
  AND organization_id = (SELECT id FROM organizations WHERE slug = 'acme');
```

From the next request on, all keys of the project are refused. Requests that have begun are
finished and charged. Nothing is deleted: files, budgets, reports, and the audit trail stay.
The audit trail does not show this change, because Polaris did not make it. To open the
project again, set the state to `'active'` and `archived_at` to `NULL`.

### Keys for applications

Give every application a service account of its own, with only the actions that it needs:

```bash
curl https://gateway.example.com/v1/service-accounts \
  -H "Authorization: Bearer $POLARIS_ADMIN_API_KEY" \
  -H 'Idempotency-Key: checkout-account' \
  -H 'Content-Type: application/json' \
  -d '{"display_name": "checkout", "roles": ["application"], "actions": ["interaction:create", "embedding:create"]}'
```

Then create a key with the `id` of the answer:

```bash
curl https://gateway.example.com/v1/api-keys \
  -H "Authorization: Bearer $POLARIS_ADMIN_API_KEY" \
  -H 'Idempotency-Key: checkout-key-2027q1' \
  -H 'Content-Type: application/json' \
  -d '{"name": "checkout 2027q1", "principal_id": "<id>", "expires_at": "2027-04-01T00:00:00Z"}'
```

- Without `actions`, a service account gets everything except `project:admin`, and a key gets
  the actions of its service account. An empty list is refused, because it would be unclear
  which of the two it means.
- Creations need an `Idempotency-Key`. If the answer was lost, send the same request again.
  For a day (`reliability.idempotency.ttl`) you get the same answer, including the key, which
  the database holds encrypted for that time. Afterwards nobody can recover it.
- A project can have 100 active service accounts and 100 active keys.
- `last_used_at` is exact to a minute.

**To replace a key**, create the new one, deploy it, wait until `last_used_at` of the old one
stands still, and revoke the old one. Set `expires_at` for keys that are replaced regularly.
Revoking a service account ends all its keys. An administrator cannot revoke the own account
or key.

### Replacing the pepper

Add the new pepper, make it the active one, and keep the old one:

```yaml
runtime:
  auth:
    api_keys:
      active_pepper_id: 2027q1
      peppers:
        2026q4: ${POLARIS_API_KEY_PEPPER_OLD}
        2027q1: ${POLARIS_API_KEY_PEPPER}
```

New keys use the active pepper, and existing ones go on using theirs. Remove the old pepper
when no active key uses it any more, and a day after the last creation with it, because the
stored answers are encrypted with it. Changes to the peppers need a restart.

## Signed tokens

Some things are handed to a client and come back later without the API key: the secret of a
realtime session, and the link to a file. They are tokens that Polaris signs with a key of
its own:

```yaml
runtime:
  security:
    token_signing:
      active_key_id: primary
      keys:
        primary: ${POLARIS_TOKEN_SIGNING_KEY}
```

Production requires the key. Without it, a gateway for evaluation makes one at every start,
and what it has signed ends with the process.

**Realtime sessions.** `POST /v1/realtime/sessions` and `/v1/audio/transcriptions/stream`
return a relative `websocket_url` and a `client_secret`. Resolve the address against the URL
under which *you* reach Polaris, with `ws` for `http` and `wss` for `https`, and send the
secret as `Authorization: Bearer <client_secret>`. The secret is good for one connection until
it expires. For projects, PostgreSQL makes sure of that across all gateways, and checks again
that the key of the creator is still active. Whatever is wrong with a secret, the answer is
401 `session_not_found`.

Browsers cannot open these sockets, because their `WebSocket` cannot send the header. A web
page needs a server between itself and Polaris.

**File links.** The `content_url` of a file contains a token, too. The link works only together
with the API key that asked for it, and expires after `files.downloads.token_ttl`.

> [!CAUTION]
> Never put a session secret or an API key into an address. Addresses end up in logs.

**To replace a signing key**, add the new one, make it active, and reload. The old key has to
stay until everything that it signed has expired, so a reload that removes it is refused.
Remove it with a later restart.

## Web pages

A request that names an `Origin` is a request from a web page. If the origin is not in
`server.cors.allowed_origins`, no CORS headers are sent, so a browser does not show the
answer to the page. WebSocket and MCP requests from such an origin are refused with 403.

## Evaluation modes

These modes are for trying things out. The production profile refuses them. They store their
data in SQLite or PostgreSQL.

| `auth.mode` | Who may call |
| --- | --- |
| `none` | everybody who can reach the listener |
| `static` | keys whose SHA-256 is in the configuration |
| `external` | users that a proxy in front of Polaris vouches for |
| `virtual_keys` | keys of projects, created with the bootstrap admin key |
| `multi-user` | keys stored in the database, some of them for administrators |

**`none`** is meant for a gateway that listens on `127.0.0.1`. Because every web page that you
visit can send requests to that address, Polaris then serves only origins that CORS lists
(403 `cors_origin_not_allowed`), and only requests whose `Host` is a local name or an IP
address (403 `host_not_allowed`).

> [!WARNING]
> If the listener of such a gateway is reachable from outside, everybody can use your provider
> accounts. Polaris warns about it when it starts.

**Keys and policies.** Every key can be limited to models. The keys and policies of a project
and the claims of `external` can also name modalities, toolsets and MCP bindings. A request needs
the permission of both the key and the policies. Without a list of models or modalities, all are
permitted. Toolsets and MCP bindings have to be named, so keys of `static` and `multi-user`,
which have no place for that, cannot use tools, except those of administrators. Several policies
of a project add up: what one of them permits is permitted. A policy that is created without
`allowed_models` permits every model, also those that another policy leaves out. The files API
is a modality of its own, `files`.

**`external`** trusts three headers:

- `X-Polaris-External-Auth`: the claims as JSON in base64url, at most 32 KiB;
- `X-Polaris-External-Auth-Timestamp`: the time in Unix seconds;
- `X-Polaris-External-Auth-Signature`: the hexadecimal HMAC-SHA-256 of the timestamp, a line
  break, and the encoded claims, keyed with `auth.external.shared_secret`. It is accepted for
  `auth.external.max_clock_skew` before and after the timestamp.

Of the claims, only `sub` is required, which names the user. The others are `project_id`,
`key_id`, `key_prefix`, `is_admin`, `rate_limit`, `expires_at` (Unix seconds or RFC 3339), and the
lists `allowed_models`, `allowed_modalities`, `allowed_toolsets` and `allowed_mcp_bindings`, each of
which also exists for the project, as `policy_models` and so on. Any other claim is refused. With
the secret `external-test-secret`, the timestamp `1777118400` and these claims:

```json
{"sub":"ada","project_id":"proj_1","allowed_models":["openai/*"],"allowed_modalities":["chat"]}
```

your proxy has to come to this signature:

```text
7b3f746d16ef6a2aa0afce5a361e26c70b7b63d3666741b791e4903609a9d568
```

> [!CAUTION]
> Use this mode only if nobody can reach Polaris except through the proxy, and the proxy removes
> these headers from the requests that it receives.

## MCP and OAuth

The MCP endpoints can accept OAuth access tokens for their resource. That has no effect on
`/v1`. See [MCP](./MCP.md).

## Errors

| Status | Code | Meaning |
| --- | --- | --- |
| 401 | `missing_api_key` | no bearer token |
| 401 | `invalid_api_key` | unknown key, or wrong secret; Polaris does not say which |
| 401 | `key_expired`, `key_revoked` | the key was right once |
| 401 | `session_not_found` | the secret of a session is wrong, used, expired or revoked |
| 403 | `action_not_allowed` | the key lacks the action |
| 403 | `admin_required` | only administrators may do this |
| 503 | `auth_lookup_failed` | the database could not be asked, so nobody is let in |

The log names the ID and the beginning of a key, never the secret.

## Checklist

- Put TLS in front of the gateway, and let only the ingress reach it.
- Keep the private listener with readiness and metrics private.
- Keep peppers and signing keys in a secret manager, different ones for each environment.
- Give the database user only the rights that it needs, and connect with TLS.
- Practice replacing keys, peppers and signing keys before you have to.
- Watch the audit trail for changes to accounts, keys and budgets.
