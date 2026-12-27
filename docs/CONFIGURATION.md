# Configuration

Polaris reads one YAML file and the files that it imports. This page explains how
these files work together, what production requires, and what to consider in each
section.

The
[JSON Schema](https://github.com/JiaCheng2004/Polaris/blob/main/schema/polaris.config.schema.json)
describes every setting with its default and its possible values. Many editors
can use it to complete and check a file.

Two files are good starting points:

- [`config/polaris.yaml`](https://github.com/JiaCheng2004/Polaris/blob/main/config/polaris.yaml)
  for evaluation on one machine, without other services;
- [`config/polaris.example.yaml`](https://github.com/JiaCheng2004/Polaris/blob/main/config/polaris.example.yaml)
  for production, with all providers.

Polaris reads the file that `--config` names. Without this option it uses the
variable `POLARIS_CONFIG`, and then `./config/polaris.yaml`.

| Question | Section |
| --- | --- |
| Which file or variable wins? | [Files](#files), [Environment variables](#environment-variables) |
| What do I need for a first try, and what for production? | [Evaluation](#evaluation), [Production](#production) |
| How do I add a provider or a model? | [Providers and models](#providers-and-models) |
| Why does production refuse a provider? | [Provider manifests](#provider-manifests) |
| Which model answers, and what if it fails? | [Routing](#routing), [Reliability](#reliability) |
| How do I limit what a project spends? | [Budgets](#budgets) |
| How do I replace the key of a provider without an outage? | [Changing a connection](#changing-a-connection) |
| What applies without a restart? | [Reload](#reload) |

## Files

Settings come from these sources. Each one wins over those before it:

1. the defaults;
2. the imported files, in the order of `imports`;
3. the file itself;
4. the [`POLARIS_*` variables](#variables-that-replace-settings);
5. the options `--port` and `--log-level`.

```yaml
version: 3

imports:
  - ./providers/openai.yaml
  - ./providers/anthropic.yaml
  - ./routing/local.yaml

runtime:
  server:
    port: 8081
```

- Every file starts with `version: 3`.
- The path of an import is relative to the file that names it. Imported files can
  import others. A cycle is an error.
- Sections are merged setting by setting. A list or a single value replaces the
  one before it as a whole.
- A section without content, such as `auth:` with nothing below it, is an error.
  So is a key that appears twice in a section.
- Anchors, aliases, and `<<` work within one file.
- White space around keys, values, and variables does not count.
- Other paths, such as `runtime.pricing.file`, `runtime.provider_manifests.directory`,
  or the file of SQLite, are relative to the directory in which Polaris runs.
- A file can have up to 4 MiB, or 8 MiB after aliases and variables are replaced,
  and all files together up to 32 MiB. Imports can be 32 levels deep and read 256
  files, where a file that is imported twice counts twice.

### Errors

Polaris does not start with a configuration that it cannot use. It reports all
problems at once, each with the file, the line, and the setting:

```text
the configuration has 4 problems:
/etc/polaris/polaris.yaml:8: runtime.server.port must be between 1 and 65535, got 80800
/etc/polaris/polaris.yaml:10: runtime.auth.mod is not a known setting; did you mean mode?
/etc/polaris/polaris.yaml:11: runtime.observability has no value; set one or remove the key
/etc/polaris/providers/openai.yaml:8: providers.openai.transport.timeout must be a duration with a unit, such as 30s or 5m, not 60
```

An unknown setting is an error, because a misspelled security setting would
otherwise have no effect. `--config-lenient` turns these errors into warnings. Use
it only for a file that was written for a newer version, and not permanently.

## Environment variables

### References

`${NAME}` in a file stands for the value of an environment variable:

```yaml
providers:
  openai:
    credentials:
      api_key: ${OPENAI_API_KEY}
```

- A name consists of capital letters, digits, and `_`. Other forms, such as
  `${name}` or `${NAME:-default}`, stay as they are and give a warning.
- References work in settings that hold text or a duration. For numbers and
  switches, use one of the variables below or a file for each environment.
- The value is used as text. It cannot add settings, and references inside it are
  not replaced.
- A variable that is not set gives a warning and counts as empty. If the setting
  is required, that is an error. The variables of providers that have no
  credentials at all are not listed. One line names these providers.

> [!CAUTION]
> Keep secrets out of the files, of command lines, and of logs. Do not print an
> expanded Compose configuration in CI.

### Variables that replace settings

An empty variable counts as not set.

| Variable | Setting |
| --- | --- |
| `POLARIS_DEPLOYMENT_PROFILE` | `runtime.deployment.profile` |
| `POLARIS_ENVIRONMENT` | `runtime.deployment.environment` |
| `POLARIS_HOST` | `runtime.server.host` |
| `POLARIS_PORT` | `runtime.server.port` |
| `POLARIS_MAX_BODY_BYTES` | `runtime.server.max_body_bytes` |
| `POLARIS_AUTH_MODE` | `runtime.auth.mode` |
| `POLARIS_BOOTSTRAP_ADMIN_KEY_HASH` | `runtime.auth.bootstrap_admin_key_hash` |
| `POLARIS_API_KEY_ACTIVE_PEPPER_ID` | `runtime.auth.api_keys.active_pepper_id` |
| `POLARIS_API_KEY_PEPPER` | the active entry of `runtime.auth.api_keys.peppers` |
| `POLARIS_EXTERNAL_AUTH_PROVIDER` | `runtime.auth.external.provider` |
| `POLARIS_EXTERNAL_AUTH_SECRET` | `runtime.auth.external.shared_secret` |
| `POLARIS_EXTERNAL_AUTH_MAX_CLOCK_SKEW` | `runtime.auth.external.max_clock_skew` |
| `POLARIS_TOKEN_SIGNING_ACTIVE_KEY_ID` | `runtime.security.token_signing.active_key_id` |
| `POLARIS_TOKEN_SIGNING_KEY` | the active entry of `runtime.security.token_signing.keys` |
| `POLARIS_STORE_DRIVER` | `runtime.store.driver` |
| `POLARIS_STORE_DSN` | `runtime.store.dsn` |
| `POLARIS_CACHE_DRIVER` | `runtime.cache.driver` |
| `POLARIS_CACHE_URL` | `runtime.cache.url` |
| `POLARIS_FILES_ENABLED` | `runtime.files.enabled` |
| `POLARIS_FILES_MAX_UPLOAD_BYTES` | `runtime.files.ingestion.max_upload_bytes` |
| `POLARIS_FILES_BLOB_STORE` | `runtime.files.storage.blob_store` |
| `POLARIS_FILES_DISK_PATH` | `runtime.files.storage.disk_path` |
| `POLARIS_LOG_LEVEL` | `runtime.observability.logging.level` |
| `POLARIS_METRICS_LISTEN_ADDRESS` | `runtime.observability.metrics.listen_address` |
| `POLARIS_OTEL_ENDPOINT` | `runtime.observability.traces.endpoint` |
| `POLARIS_OTEL_SERVICE_NAME` | `runtime.observability.traces.service_name` |
| `POLARIS_OTEL_INSECURE` | `runtime.observability.traces.insecure` |
| `POLARIS_OTEL_SAMPLE_RATIO` | `runtime.observability.traces.sample_ratio` |

If no active id is configured for the pepper or the signing key, the id is
`primary`.

`POLARIS_CONFIG_PATH` belongs to Docker Compose: it names the file on the host
that is mounted into the container. Polaris itself does not read it.

## Evaluation

The evaluation profile runs as a single process and needs no other service:

```yaml
version: 3

runtime:
  deployment:
    profile: evaluation
    environment: local
  server:
    host: 127.0.0.1
    port: 8080
  auth:
    mode: none
  store:
    driver: sqlite
    dsn: ./polaris.db
  cache:
    driver: memory
```

> [!WARNING]
> It is made for development. Do not use it for a public address, for more than one
> instance, for hard spending limits, or for sensitive data.

## Production

This is a minimal configuration for production. Save it as
`config/production.local.yaml`, which Git ignores, or mount it from your
deployment system.

```yaml
version: 3

imports:
  - ./providers/openai.yaml

runtime:
  deployment:
    profile: production
    environment: prod

  server:
    host: 0.0.0.0
    port: 8080
    cors:
      allowed_origins: [https://app.example.com]

  auth:
    mode: project
    api_keys:
      active_pepper_id: primary
      peppers:
        primary: ${POLARIS_API_KEY_PEPPER}

  security:
    token_signing:
      active_key_id: primary
      keys:
        primary: ${POLARIS_TOKEN_SIGNING_KEY}

  store:
    driver: postgres
    dsn: ${DATABASE_URL}
    max_connections: 20

  cache:
    driver: valkey
    url: ${VALKEY_URL}
    rate_limit:
      enabled: true
      default: 60/min
      fail_mode: closed

  control_plane:
    enabled: true
    admission:
      default_reservation_nanos: 1000000000 # 1 USD

  reliability:
    shed:
      enabled: true
      global_max_inflight: 256
      per_provider_max_inflight: 64

  files:
    enabled: true
    storage:
      inline_max_bytes: 0
      max_project_bytes: 10737418240 # 10 GiB
      max_project_files: 10000
      blob_store: s3
      deployment_id: primary-files
      s3:
        endpoint: ${POLARIS_FILES_S3_ENDPOINT}
        bucket: ${POLARIS_FILES_S3_BUCKET}
        region: ${POLARIS_FILES_S3_REGION}
        access_key_id: ${POLARIS_FILES_S3_ACCESS_KEY_ID}
        secret_access_key: ${POLARIS_FILES_S3_SECRET_ACCESS_KEY}
        use_ssl: true
    lifecycle:
      active_key_id: primary
      keys:
        primary: ${POLARIS_FILE_LIFECYCLE_KEY}
      default_ttl: 720h
      max_ttl: 2160h

  provider_manifests:
    enabled: true
    directory: ./config/provider-manifests

  pricing:
    fail_on_missing: true
```

The production profile rejects a configuration unless all of this is true:

- **Identity:** `runtime.auth.mode` is `project` with at least one pepper,
  `runtime.control_plane.enabled` is on, and there is a token signing key.
- **Dependencies:** the database is PostgreSQL, the cache is Valkey, and files are
  stored in S3. Every connection uses TLS and checks the certificate, also those
  to providers and to the trace collector, and files are downloaded by URL only
  over `https`.
- **Limits:** rate limiting is on with `fail_mode: closed`, load shedding has both
  limits, and files have limits for size, number, and lifetime.
- **Costs:** `runtime.pricing.fail_on_missing` is on, the default reservation is
  positive, every model has a price, and every chat and audio model has
  `max_output_tokens`.
- **Evidence:** idempotency, the audit trail, and provider manifests are on.
- **Providers:** every provider has a `deployment_id`.
- **Operations:** readiness and metrics have a private address of their own.
- **Evaluation features are off:** tools, MCP, the semantic cache, and the
  `llm_judge` detector.

The pepper, the signing key, and the file key are three independent random values
of at least 32 bytes each. Keep them in a secret manager. Each one has an id: to
replace a key, add a new entry, make it the active one, and keep the old entry
while something still depends on it.

> [!IMPORTANT]
> The provider manifests that come with Polaris are quarantined, because nobody has
> verified them yet. Production therefore refuses all provider operations until you
> decide otherwise, and even then admits only plain requests. Read
> [Provider manifests](#provider-manifests) before you plan with production.

> [!CAUTION]
> `runtime.security.dangerously_allow_insecure_dependency_transport` switches off
> the TLS rules for PostgreSQL, Valkey, S3, traces, and downloads by URL. It exists
> for isolated test setups only.

## Server and browsers

### Limits and timeouts

`runtime.server.max_body_bytes` limits every request. Some requests have a lower
limit:

| Request | Limit |
| --- | --- |
| administration | 64 KiB |
| JSON | 8 MiB |
| JSON with the address of a file | 1 MiB |
| image edits and transcriptions | 64 MiB |
| file uploads | `runtime.files.ingestion.max_upload_bytes`, and 1 MiB for the form |

Compressed requests are rejected with status 415. A JSON body can have up to
100,000 objects and arrays.

`read_timeout` limits how long a caller may pause while it sends a request, and
`write_timeout` how long it may take to accept each part of the answer. Neither
limits the whole transfer, so a slow upload or a long stream is fine as long as it
moves. The end of every request is its
[`request_deadline`](#limits-for-a-request).

Polaris speaks HTTP/1.1 and offers no TLS itself: put it behind a proxy that you
trust.

### Stopping

On SIGTERM, `/ready` changes to `draining`. For `drain_delay`, Polaris goes on as
before, so that load balancers can notice. Then it accepts nothing new, asks the
realtime sessions to end, and waits for the requests that are running. What has not
ended after `shutdown_timeout`, of which `drain_delay` is a part, is cut off.

Afterwards Polaris still records what these requests have cost, and writes the
usage records and audit events that are waiting. Let the orchestrator wait at least
15 seconds longer than `shutdown_timeout` before it kills the process. A second
signal ends the process at once.

### Web pages

`runtime.server.cors` decides which web pages may call the gateway. It does not
replace authentication. List exact origins; only the port can be `*`, as in
`http://localhost:*`. The defaults of `allowed_headers` and `exposed_headers` have
everything that Polaris and MCP clients use. A list of your own replaces them.

WebSocket and MCP requests that name an `Origin` are accepted only if CORS is on and
the origin is listed. With `runtime.auth.mode: none`, this holds for every request.
Programs outside a browser send no origin and are not affected.

## Authentication

| `runtime.auth.mode` | Meaning |
| --- | --- |
| `project` | API keys of projects in PostgreSQL; the only mode for production |
| `none` | no authentication, for a gateway that only this machine can reach |
| `static` | fixed keys in the file |
| `external` | signed identity headers of a proxy that you trust |
| `virtual_keys`, `multi-user` | keys in the evaluation database |

`runtime.security.token_signing` signs download links and realtime sessions, and
in evaluation also the ids of video jobs. Without a key of its own, a gateway for
evaluation makes one at the start, so all of these end with the process.
[Authentication](./AUTHENTICATION.md) explains how to create projects and how to replace
peppers and signing keys.

## Database

Polaris works with PostgreSQL 16 to 19. Earlier versions are not tested.

Production requires `sslmode=verify-full` in `runtime.store.dsn`, for every host
in it. The PostgreSQL parameters `sslrootcert`, `sslcert`, and `sslkey` add a
private certificate authority or a client certificate. Mount such files read-only
at the path that the connection string names.

Make a backup and run the migrations before you start a new version:

```bash
make migrate CONFIG=./config/production.local.yaml
```

> [!WARNING]
> Migrations only go forward. To go back, restore a backup together with the version of
> Polaris that wrote it.

A gateway starts only if the database has exactly the migrations that it knows.
Instances of the earlier version that are running go on after the migration, but
none can start any more. Some migrations have conditions:

- Version 12 drops columns that earlier builds write. Stop those builds first.
  Realtime sessions without a provider revision end with this migration.
- Version 5 refuses a database with stored files or provider files, because
  earlier versions did not record which account owns them. Delete these files with
  the earlier build first. Files inside the database are not affected.
- A PostgreSQL database from before v0.1 cannot be migrated. Use a new database
  and create the projects again.

`runtime.store.log_retention_days` sets how long usage records are kept, and
`runtime.store.audit_retention_days` how long the audit trail is kept. Older
records are deleted in small steps, counted in UTC. If you have to keep the audit
trail longer, export it in time.

SQLite is for one evaluation process. It does not coordinate several instances.

### Backups

Three things need a backup:

- **PostgreSQL** holds the projects, permissions, budgets, jobs, the records of the
  files, the audit trail, and the hashes of the API keys.
- **The S3 bucket** holds the content of the files.
- **The secrets:** no API key works without its pepper. Without the file key, Polaris
  does not recognize its own files any more, and does not start while there are any.
  Without the signing key, only links and sessions that are open at the moment end.

Valkey holds counters and cached answers, and needs none.

A restored database is a step back in time. Point-in-time recovery keeps the step
small. Before you let requests in, think of what happened after the backup:

- API keys and service accounts that were revoked since then **work again**. Revoke
  them again. Newer keys are unknown.
- The budgets do not know what was spent since then.
- Files that were deleted since then are listed again, but their content is gone:
  the answer is 404 `file_not_found`. Delete them again. The objects of newer files
  stay in the bucket, and nothing refers to them.
- Newer idempotency keys are unknown, so a repeated creation happens again.

## Cache and rate limits

```yaml
runtime:
  cache:
    driver: valkey
    url: ${VALKEY_URL} # rediss://:password@host:6379/0
    tls:
      ca_file: /run/secrets/valkey-ca.pem
      cert_file: /run/secrets/valkey-client.pem
      key_file: /run/secrets/valkey-client.key
    rate_limit:
      default: 600/min
      fail_mode: closed
```

Polaris is tested with Valkey 8 and 9. Production requires `rediss://` with a
password. All settings below
`runtime.cache.tls` are optional: `ca_file` adds a certificate authority to those
of the system, and `cert_file` and `key_file` belong together. The files are read
at the start.

A rate limit has the form `60/min`: a number of requests and `second`, `minute`,
`hour`, or `day`. It applies to each API key over a sliding window. File uploads,
other requests for files, and all remaining requests are counted separately.
Requests that were refused do not count, so a client that keeps trying still gets
what the limit allows. If Valkey is unreachable, `fail_mode: open` counts in each
process separately, and `fail_mode: closed` answers with status 503.

`runtime.cache.response_cache` stores the responses to embedding requests and
returns them for identical requests. No other response is stored this way. The
[semantic cache](./SEMANTIC_CACHE.md) for chat completions is not available in
production.

Valkey holds nothing that must not be lost: keys, budgets, jobs, and idempotency
records are in PostgreSQL.

## Reliability

### Limits for a request

```yaml
runtime:
  reliability:
    attempt_budget:
      max_attempts: 16
      request_deadline: 15m
      stream_idle_timeout: 90s
```

- `max_attempts` limits the calls that one request can cause: retries, redirects,
  fallbacks, hedging, and WebSocket connections together, from 1 to 32. A model
  with an `audio_pipeline` needs at least 2.
- `request_deadline` ends a request with everything that belongs to it, however
  long it has been streaming. A realtime session cannot be longer than this.
- `stream_idle_timeout` ends a transfer that makes no progress.

Retries, hedged requests, and fallbacks after a temporary failure also have to stay
within `runtime.reliability.retry_budget_ratio`: 0.2 allows one of them for five
recent successful requests. Each process may make ten more, so that single failures
can be repeated when there is little traffic.

### Circuit breakers

A circuit keeps requests away from something that fails. Every model of a provider
has a circuit, and so has the provider itself:

- The circuit of the provider counts only failed connections: errors of DNS or
  TLS, and connections that were refused or reset before the request was sent. For
  Google Vertex, access tokens that cannot be obtained count as well.
- The circuit of a model counts everything else that goes wrong when the model is
  called: status 429 and 5xx, timeouts, and broken answers, but also refused
  credentials (401, 403), an exhausted quota (402), and an unknown model (404).
- Errors that the caller caused (400, 413, 422) do not count. Neither do requests
  that the gateway or the caller ended.
- Requests without a model, such as file uploads and the status of a video job,
  can only report a failed connection.

`runtime.reliability.breaker_defaults` applies to each circuit separately. With
the defaults, a circuit opens when at least 20 requests have ended within 30
seconds and at least half of the requests failed. Running requests count as
successful for their first 20 seconds, because failures are often known sooner than
successes. After 30 seconds an open circuit lets test requests pass: three
successful ones close it, and a failed one opens it again.

### Load shedding

`runtime.reliability.shed` limits how many requests run at the same time, in the
process and for each provider. More requests are rejected with status 503 instead
of waiting.

### Idempotency

Creating a video job, a file, a service account, an API key, or a budget must not
happen twice because a client repeats its request. With
`runtime.reliability.idempotency`, a repeated request with the same
`Idempotency-Key` gets the first response again. `ttl` sets for how long. It must be
at least one minute longer than `request_deadline`.

## Budgets

Before a request goes to a provider, Polaris reserves the most that it can cost in
the budget of the project. Afterwards it charges the actual costs. If they stay
unknown, for example because the connection broke, it charges at least the whole
reservation. A response from the cache costs nothing, and neither does a request
that every provider refused. [Pricing](./PRICING.md) has the details.

Some costs cannot be calculated in advance, for example of requests with images or
documents. For these, `runtime.control_plane.admission` sets the amount:

```yaml
runtime:
  control_plane:
    admission:
      default_reservation_nanos: 1000000000 # 1 USD
      operation_reservations:
        videos: 10000000000
      hold_duration: 30m
```

- Amounts are in nano-USD. Choose them so that no request can cost more. A lower
  amount lets a project exceed its budget; a much higher one leaves less room for
  requests at the same time.
- The operations are `interactions`, `chat_completions`, `responses`, `messages`,
  `embeddings`, `images`, `videos`, `voice` (speech and transcription), and
  `realtime`. The others use `default_reservation_nanos`.
- `hold_duration` is for processes that stop in the middle of a request. After
  this time their reservations are charged in full, because nobody can tell whether
  the provider did the work. It must be at least one minute longer than
  `request_deadline`.

## Files

```yaml
runtime:
  files:
    ingestion:
      max_upload_bytes: 52428800
      allowed_mime: [application/pdf, text/*, image/*, audio/*]
    storage:
      max_project_bytes: 10737418240
      max_project_files: 10000
      max_staged_bytes_per_project: 1073741824
      blob_store: s3
      deployment_id: primary-files
      s3:
        endpoint: ${POLARIS_FILES_S3_ENDPOINT}
        bucket: ${POLARIS_FILES_S3_BUCKET}
        region: ${POLARIS_FILES_S3_REGION}
        access_key_id: ${POLARIS_FILES_S3_ACCESS_KEY_ID}
        secret_access_key: ${POLARIS_FILES_S3_SECRET_ACCESS_KEY}
        use_ssl: true
    lifecycle:
      default_ttl: 720h
      max_ttl: 2160h
```

- **Size:** an upload can have up to 1 GiB. `runtime.server.max_body_bytes` must be
  at least 1 MiB higher than `max_upload_bytes`.
- **Temporary space:** uploads are written to the temporary directory of the
  process and then sent to S3. Plan for the largest upload times the number of
  uploads at the same time, on an encrypted disk.
- **Access:** everybody with the right `file:read` can read all files of the
  project. Use separate projects for data that must stay separate.
- **Lifetime:** a file without `expires_at` lives for `default_ttl`. Callers can
  ask for up to `max_ttl`. Deleted and expired files are unavailable at once; the
  copies in S3 and at providers are removed shortly afterwards.
- **Uploads that broke off:** what they left behind is deleted after
  `upload_grace_period`, which must be at least one minute longer than
  `request_deadline`.
- **S3:** use a private bucket and an access key that is limited to it. It needs to
  read, write, and delete objects, and should be able to list and abort multipart
  uploads: large files are sent in parts, and the parts of a broken upload are
  deleted that way. The scheme of `endpoint` and `use_ssl` must agree. `ca_file`,
  `server_name`, `client_cert_file`, and `client_key_file` are for private
  certificates; they are read at the start.
- **Downloads by URL:** `runtime.files.ingestion.allow_url` lets callers name an
  address from which the gateway downloads a file. It is off by default. Private
  addresses are always refused, and so is `http` unless
  `runtime.files.ssrf.allowed_schemes` lists it, which production does not permit.

### Changing the storage

Stored files belong to the connection that stored them. When the bucket, the
endpoint, or the access key changes, give the new connection a new
`deployment_id` and move the old one to `retained_authorities`:

```yaml
runtime:
  files:
    storage:
      blob_store: s3
      deployment_id: files-new
      s3:
        endpoint: ${POLARIS_FILES_S3_ENDPOINT}
        bucket: ${POLARIS_FILES_S3_BUCKET}
        access_key_id: ${POLARIS_FILES_S3_ACCESS_KEY_ID}
        secret_access_key: ${POLARIS_FILES_S3_SECRET_ACCESS_KEY}
        use_ssl: true
      retained_authorities:
        - blob_store: s3
          deployment_id: files-old
          s3:
            endpoint: ${POLARIS_FILES_OLD_S3_ENDPOINT}
            bucket: ${POLARIS_FILES_OLD_S3_BUCKET}
            access_key_id: ${POLARIS_FILES_OLD_S3_ACCESS_KEY_ID}
            secret_access_key: ${POLARIS_FILES_OLD_S3_SECRET_ACCESS_KEY}
            use_ssl: true
```

On a retained connection, the gateway only reads and deletes files. If you restart
the instances one after the other, each of them must know both connections all the
time: first add the new one to `retained_authorities` everywhere, and only then
exchange the two.

Keep the old connection, and the key in `runtime.files.lifecycle.keys` that was
active with it, until its files are gone. Polaris does not start while the database
refers to a connection that is missing.

## Provider manifests

A manifest says what was tested for an operation of a provider, and when. With
`runtime.provider_manifests.enabled`, Polaris checks it before every call: the
model, the deployment and region, the age of the evidence, and each feature that
the request uses. If something is missing, the caller gets
`provider_operation_ineligible` with the reasons, and the provider is not called.

Five settings accept less than tested operations: `allow_quarantined`,
`allow_preview`, `allow_experimental`, `allow_deprecated`, and
`allow_faithful_emulation`. All are off by default, and production never allows
deprecated operations. All manifests of this version are quarantined, so production
refuses every provider operation without a decision of yours. This admits OpenAI,
Anthropic, Google, xAI, and the other providers of the core
[tier](./PROVIDERS.md#what-is-there); the remaining ones also need
`allow_experimental`:

```yaml
runtime:
  provider_manifests:
    enabled: true
    directory: ./config/provider-manifests
    allow_quarantined: true
    allow_preview: true
    contexts:
      google-vertex:
        deployment: production
        region: us-central1
```

> [!IMPORTANT]
> No setting adds a feature that a manifest does not declare. Those that come with
> Polaris declare only the basics, for example text and streaming for chat. Requests
> with functions, images, documents, JSON schemas, or reasoning are therefore refused
> in production, although the adapters support them. If you have tested them, keep
> [manifests of your own](./PROVIDERS.md#runtime-gate) that declare them.

These settings accept a risk and certify nothing. Test the operations that you need
first, as [Provider validation](./PROVIDER_VALIDATION.md) describes. Keep the
settings in your own file, and remove them when the operations are certified.

## Providers and models

```yaml
providers:
  openai:
    deployment_id: openai-main
    credentials:
      api_key: ${OPENAI_API_KEY}
    transport:
      base_url: https://api.openai.com/v1
      timeout: 60s
      retry:
        max_attempts: 2
        initial_delay: 250ms
    models:
      use: [gpt-6-luna, my-tuned-model]
      overrides:
        my-tuned-model:
          modality: chat
          capabilities: [streaming, function_calling]
          context_window: 128000
          max_output_tokens: 16384
```

A provider without credentials is left out with a warning. The files in
[`config/providers`](https://github.com/JiaCheng2004/Polaris/tree/main/config/providers)
show the credentials that each provider needs.

**Models.** `use` selects models from the built-in catalog. `overrides` replaces
single values, or describes a model that the catalog does not have; this needs at
least `modality`. An override for a model that `use` does not name is an error. The
only exception is a file whose `use` replaces the longer one of an imported file.

**Output limit.** Requests with a higher `max_tokens` than `max_output_tokens` are
rejected. For requests without `max_tokens`, a budget reserves the costs of this
many tokens. If a provider documents no limit, use the context window.

**Addresses.** `base_url`, `endpoint`, and the addresses of realtime sessions must
use `https` or `wss`. Only the evaluation profile accepts `http` and `ws`, and only
for the own machine. Such an address receives your credentials, so check a change
with care.

**Time limits.** `timeout` applies to ordinary calls. A stream or a large transfer
only has to begin within this time.

**Retries.** Only calls that are safe to repeat are repeated. The wait is random
and grows with every attempt.

**Files at the provider.** `files_base_url` is the address of the files API. It is
never derived from `base_url`. Qwen needs it to accept files; see
[Providers](./PROVIDERS.md).

**Prices.** `billing` selects other prices in the rate card, if the provider
guarantees them for this connection:

```yaml
providers:
  openai:
    billing:
      tier: priority
```

It changes how costs are calculated and nothing at the provider. `tier` is
`batch`, `flex`, `priority`, or `standard`; `deployment` names a deployment in the
rate card. Polaris does not start if a selected model has no such prices. See
[Pricing](./PRICING.md).

### Changing a connection

The account, the credentials, and the addresses of a provider form a connection.
Realtime sessions, video jobs, and files at the provider belong to the connection
with which they were created. A changed connection therefore needs a new
`deployment_id`, and the old one stays in the configuration while something depends
on it:

- `runtime_authorities` finish realtime sessions and video jobs. They get no new
  requests. `retain_until` is the end of this, at most eight days ahead.
- `cleanup_authorities` only delete the files that Polaris has stored with the
  provider. This happens a day after each was stored.

> [!WARNING]
> Leave the files that Polaris has stored with a provider alone in the provider's own
> console. Polaris would go on referring to them, and requests with such a file would
> fail until somebody deletes it in Polaris and uploads it again.

```yaml
providers:
  openai:
    deployment_id: openai-new
    credentials:
      api_key: ${OPENAI_API_KEY}
    runtime_authorities:
      - deployment_id: openai-old
        retain_until: ${OPENAI_RETIRED_RETAIN_UNTIL} # 2030-01-31T00:00:00Z
        credentials:
          api_key: ${OPENAI_RETIRED_API_KEY}
        models:
          use: [gpt-realtime-2.1]
    cleanup_authorities:
      - deployment_id: openai-old
        credentials:
          api_key: ${OPENAI_RETIRED_API_KEY}
```

While instances are restarted one after the other, each of them must know both
connections. This takes three steps:

1. Leave the old connection active. Add the new one to `cleanup_authorities`, and to
   `runtime_authorities` with its audio, streaming transcription, and video models.
   Restart all instances.
2. Make the new connection active, and put the old one into `runtime_authorities`
   and `cleanup_authorities`, as shown above. Restart all instances.
3. Wait until nothing depends on the old connection: seven days for video jobs, and
   the longest `session_ttl` for realtime sessions, counted from the last restart
   of step 2. Then remove the old entry from `runtime_authorities`. Remove it from
   `cleanup_authorities` after two days. An instance that still finds files of the
   old connection in the database does not start and names the provider.

All instances must share the signing keys during this time. If an entry appears in
both lists, its credentials and transport must be the same. An entry of
`runtime_authorities` whose time is over is ignored with a warning, so a restart
still works.

**Google Vertex** can use the Application Default Credentials of the machine for
the active connection. An old connection needs a `credentials_file` instead: the
absolute path of a `service_account` or `external_account` file of up to 1 MiB.
Polaris reads it once. Use a new path for every `deployment_id`, and never replace
the content of a mounted file. An `external_account` file can name the place that
tokens come from, so protect it like a private key.

## Routing

```yaml
routing:
  aliases:
    default-chat: openai/gpt-6-luna
  selectors:
    tools-chat:
      modality: chat
      capabilities: [streaming, function_calling]
      providers: [openai, anthropic]
  fallbacks:
    - from: openai/gpt-6-luna
      to: [anthropic/claude-haiku-5-5]
  policies:
    - match:
        model: openai/*
      strategy: least_latency
      hedge:
        delay_ms: 800
        max_extra: 1
```

- An **alias** is another name for a model. Applications that use it do not change
  when the model does.
- A **selector** chooses a model by what it has to support.
- If names collide, `provider/model` wins over your aliases, these over your
  selectors, and these over the aliases and families of the built-in catalog. A name
  that you use stays yours, also while its model is not available.
- **Fallbacks** are tried in their order when a conversation fails before the
  answer begins. A fallback is left out if it lacks something the request needs, if
  the caller may not use it, or if the selector or the routing options of the
  request rule it out. In production, a fallback that is not configured as a model
  is an error.
- A **policy** changes the order for conversations. The first one that matches the
  chosen model applies. A request for an exact `provider/model` goes to that model
  first and is not hedged, so policies only affect requests that use another name.

| `strategy` | Order |
| --- | --- |
| `static` | as configured; this is the default |
| `round_robin` | each model takes its turn |
| `least_latency` | the shortest time until the answer begins; failures count as lost time |
| `cost_optimized` | the lowest price in the rate card |
| `adaptive` | a mixture of success, latency, and price, set by `weights` |

With every strategy but `static`, models that cannot be called at the moment, for
example because of an open circuit, come last.

With `hedge`, Polaris asks another model if there is no answer after `delay_ms`,
and uses the first answer. Both calls cost money. Streams are not hedged.

### Model patterns

In `match.model` of routing policies and [guardrails](#guardrails), and in
`runtime.auth.static_keys[].allowed_models`, `*` stands for any text, including
none and including `/`. There are no other special characters, and patterns with
`?`, `[`, `]`, `{`, `}`, or `\` are not valid. For example, `openai/*` matches all
models of OpenAI, and `*llama*` matches Llama models of every provider.

## Guardrails

```yaml
runtime:
  guardrails:
    enabled: true
    policies:
      - name: no-credentials
        phase: both
        action: redact
        fail_mode: closed
        match:
          model: "*"
        detectors:
          secrets:
            types: [aws_access_key, openai_api_key, pem]
```

Every policy needs a unique `name`, `phase` (`request`, `response`, or `both`),
`action` (`observe`, `redact`, or `block`), `fail_mode` (`open` or `closed`), a
[pattern](#model-patterns) in `match.model`, and at least one detector:

| Detector | Options |
| --- | --- |
| `pii` | `types`: `email`, `phone`, `ssn`, `credit_card`, `iban`, `ipv4`, `ipv6` |
| `secrets` | `types`: `aws_access_key`, `github_pat`, `slack_token`, `openai_api_key`, `anthropic_api_key`, `google_api_key`, `jwt`, `pem`, `gcp_sa`, `high_entropy` |
| `prompt_injection` | `threshold`, from 0 to 1 |
| `content` | `terms` |
| `webhook` | `url`, with `https` in production, and `timeout_ms` up to 30000 |
| `llm_judge` | `model`, `prompt`, and `timeout_ms` up to 30000; not in production |

Without `types`, all types count except `high_entropy`. [Guardrails](./GUARDRAILS.md)
describes what the detectors find and how to introduce a policy.

## Tools and MCP

`runtime.tools` and `runtime.mcp` are for evaluation, because tools are not yet
separated by project. [MCP](./MCP.md) describes them.

## Observability

```yaml
runtime:
  observability:
    metrics:
      listen_address: 127.0.0.1:9090
    logging:
      level: info
      format: json
    traces:
      enabled: true
      endpoint: ${POLARIS_OTEL_ENDPOINT}
      insecure: false
      sample_ratio: 0.1
```

In production, the public address serves the API and `/health`. `/ready` and the
metrics are at `runtime.observability.metrics.listen_address`, which must be a
loopback or private address with a port of its own. Let only your orchestrator and
your metrics collector reach it. In evaluation, the public address serves
everything. `runtime.observability.metrics.path` cannot begin with `/health`,
`/ready`, `/v1`, or `/mcp`, which have other uses.

Traces go to an OpenTelemetry collector over OTLP/HTTP. If its address has no path,
`/v1/traces` is added. `sample_ratio` is the share of the requests that are traced.
A request that already belongs to a trace is traced if that trace is.

`insecure` must be `true` for an `http://` address and `false` for `https://`, so
that a typing mistake cannot switch TLS off. For private certificates, use the
standard variables
`OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE`,
`OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE`, and
`OTEL_EXPORTER_OTLP_TRACES_CLIENT_KEY`.

Every request leaves one line `http request` in the log. It names the route, the
status, the duration, the project, the prefix of the key, the model, the provider, and
the number of tokens. `request_id` is the one that the caller got in `X-Request-ID`. A
failed request also has `error_type`, `error_code`, and in `upstream` what the
provider reported. The level is `INFO`, `WARN` for a status of 500 or more, and `ERROR`
for a fault in Polaris itself.

Polaris does not write prompts or answers to logs, metrics, or traces. It does log
the error messages of providers, which can quote a part of a request.
`runtime.observability.audit` can be switched off in evaluation only.

## Reload

Polaris watches all its configuration files, and also reloads on `SIGHUP`. It
checks the new configuration completely before it uses it. If something is wrong,
it logs all problems and keeps the current configuration. Requests that are already
running finish with the configuration they started with.

A reload that changes one of these is refused; restart instead:

- `runtime.deployment` and `runtime.server`, including CORS;
- `runtime.auth.mode`, and in production the peppers;
- `runtime.store`, and the driver, address, and TLS files of `runtime.cache`;
- the storage connections of `runtime.files`;
- `runtime.pricing.file` and `runtime.pricing.reload_interval_seconds`; changes
  inside the price file are picked up;
- the log format, the path and address of the metrics, traces, and the audit trail;
- the authentication of `runtime.mcp`;
- `runtime.security.dangerously_allow_insecure_dependency_transport`;
- the list of providers and their connections: `deployment_id`, `credentials`,
  `transport`, `cleanup_authorities`, and `runtime_authorities`.

Signing keys and file keys can be added and made active by a reload, but not
changed or removed, because valid tokens and stored files may depend on them.

Everything else applies to new requests right after the reload, for example models,
routing, guardrails, rate limits, and the log level.

## Checking a configuration

```bash
go run ./cmd/polaris --config ./config/polaris.yaml --verify-models
```

This loads the configuration, reports its problems, and lists the models. It calls
no provider. `--verify-models-json` prints the same as JSON. `make config-check`
checks the files of this repository.
