# Load testing

Polaris promises no throughput numbers, because they depend on your servers, your
providers, and your traffic. This page shows what is tested already, how to put load
on your own installation, and how to measure what the gateway itself costs.

## What is tested already

- `make test` runs the gateway with imitations of providers: slow, broken and
  malformed answers, callers who hang up, repeated calls, and fallbacks.
- `make integration` runs on real PostgreSQL, Valkey and S3 servers. It lets
  concurrent requests compete for the end of a budget, for the same idempotency key,
  and for the work of crashed processes. It also starts a production gateway, cuts its
  connections to each server, and restores them.
- `make production-smoke` migrates and starts the production image.

These tests do not tell you how fast your servers are, how your load balancer behaves,
or how much your providers let through.

## With real providers

The load check starts a gateway with SQLite and a cache in memory, and sends requests
to the providers whose credentials it finds in the environment:

```bash
export OPENAI_API_KEY=...
POLARIS_LOAD_REPORT=./load.md make load-check
```

> [!WARNING]
> This costs money, most of it for the videos. Use keys with a spending limit, and never
> run it for pull requests of strangers.

| Scenario | What happens | Needs |
| --- | --- | --- |
| one after the other | chats, then images | OpenAI |
| from the cache | the same embedding again, which has to come from the cache | OpenAI |
| at the same time | chats, streams, embeddings, images and transcripts | OpenAI |
| realtime sessions | sessions that speak a sentence | OpenAI |
| videos | videos of 4 seconds, until they are complete and downloaded | Google Vertex, Replicate or ByteDance |

After each scenario, `/ready` and `/metrics` have to answer, and usage records have to
exist. A scenario without credentials is reported as skipped. The report is a Markdown
table with the number of requests, the median, and the slowest one.

| Variable | Default | Meaning |
| --- | ---: | --- |
| `POLARIS_LOAD_CHAT_REPEATS` | 20 | chats one after the other |
| `POLARIS_LOAD_SYNC_REPEATS` | 3 | images one after the other, and embeddings from the cache |
| `POLARIS_LOAD_BURST_PARALLEL` | 5 | requests at the same time |
| `POLARIS_LOAD_AUDIO_SESSIONS` | 5 | realtime sessions at the same time |
| `POLARIS_LOAD_VIDEO_JOBS` | 5 | videos at the same time |
| `POLARIS_LOAD_REPORT` | | file for the report |
| `POLARIS_LOAD_PROVIDER_REPLICATE=1` | | also use Replicate for videos |

With 0 requests, a scenario is left out.

## On your own servers

The load check cannot replace a test of what you run: the image, configuration, servers
and load balancer of your production, with at least two gateways. Any HTTP load generator
can send the requests.

1. Decide which question the test answers, and which result is good enough.
2. Create a project for the test, with a budget and a key of its own.
3. To load the gateway and not a provider, let `transport.base_url` of a provider point to
   an imitation that answers after a realistic time. In production its address has to use
   `https`.
4. Send the mix of requests that you expect. Streams and realtime sessions hold a
   connection for a long time, so count them apart.
5. Write down the version, the configuration, the servers and the load together with the
   result.

These settings end the growth first:

| Setting | What callers see at the limit |
| --- | --- |
| `reliability.shed.global_max_inflight` | 503 `server_overloaded` |
| `reliability.shed.per_provider_max_inflight` | the next fallback, or 503 `provider_unavailable` |
| `cache.rate_limit` | 429 `rate_limit_exceeded` with `Retry-After` |
| `store.max_connections` | longer answers. All gateways together must stay below the limit of PostgreSQL. |
| the budget of the project | 429 `budget_exceeded` |
| the provider's own limit | the next fallback, or 429 `provider_rate_limit` |

## What to watch

The Grafana dashboard in `deployments/grafana` shows the metrics of the gateway:

- `polaris_requests_total` by status, and `polaris_request_duration_seconds`,
- `polaris_provider_latency_seconds`: the difference to the request's duration is the
  gateway's share,
- `polaris_active_streams`,
- `polaris_shed_total`, `polaris_rate_limit_hits_total` and `polaris_budget_denials_total`:
  what has been refused, and why,
- `polaris_provider_errors_total`, `polaris_failovers_total` and `polaris_breaker_state`:
  what the providers do,
- `polaris_usage_dropped_total`: usage records that were lost because the database could
  not keep up. It has to stay 0.

Beside these, watch memory (`process_resident_memory_bytes`), goroutines
(`go_goroutines`), and file descriptors (`process_open_fds`) of the process, the
connections and locks of PostgreSQL, and the errors of Valkey and S3.

When all requests have ended, these numbers go back to where they were, and
`usage.reserved_nanos` of every budget in `GET /v1/budgets` is 0.

## Failures worth trying

| What you do | What should happen |
| --- | --- |
| Stop a gateway with `SIGTERM` while it streams | `/ready` answers 503. Running answers have until `server.shutdown_timeout` to end. The load balancer loses no request if `server.drain_delay` is longer than it needs to notice. |
| Kill a gateway with `SIGKILL` | Its requests break off. What they had reserved is held until `control_plane.admission.hold_duration` is over, and then charged in full if a provider may have worked, or else released. The key of such a request answers 409 `idempotency_in_progress`. After the lease has ended, it answers `idempotency_indeterminate` if a provider may have worked, or else is free again. |
| Stop Valkey | 503 `rate_limiter_unavailable`, and `/ready` answers 503. Both end by themselves when Valkey is back. |
| Stop PostgreSQL | 503 `auth_lookup_failed`, and `/ready` answers 503. `/health` still answers 200. |
| Stop the object store | Uploads and downloads of files fail with 503. Conversations without files go on. |
| Let a provider answer 429 or 5xx | The gateway repeats what it may repeat, circuits open, fallbacks answer. |
| Let a provider accept requests and never answer | 504 `provider_timeout` after `transport.timeout`. It costs its whole reservation, because the provider may have worked. |

## Benchmarks

```bash
make bench
```

This measures what the gateway adds to a request, without a network in between, and the
parts that work on large texts or many entries: guardrails, routing, the caches, and the
JSON reader. To see whether a change made something slower, compare two versions on the
same quiet machine with [benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat):

```bash
go test -run '^$' -bench . -benchmem -count 10 ./internal/gateway > old.txt
# change the code
go test -run '^$' -bench . -benchmem -count 10 ./internal/gateway > new.txt
benchstat old.txt new.txt
```
