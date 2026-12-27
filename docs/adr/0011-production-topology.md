# 0011: Standardize the production topology

- Status: accepted

## Context

Supporting every embedded and distributed combination creates an untestable
matrix. Polaris needs one credible production path and one easy local path.

## Decision

Production uses Polaris gateway replicas, PostgreSQL, Valkey-compatible cache,
and external S3-compatible object storage. The gateway binary includes bounded
maintenance loops. Docker Compose is the local/integration reference. The v0.1
repository does not ship a separate worker binary or Helm chart. No NATS,
Temporal, gRPC control plane, WebRTC, or service mesh is required.
The public listener exposes liveness only; dependency readiness and Prometheus
metrics use a distinct loopback/private operations listener and a profile-aware
built-in healthcheck.

## Consequences

Operators get a finite documented topology and release tests can reproduce its
dependency protocols. A separate worker artifact, Kubernetes chart, or
additional infrastructure requires measured need, implementation evidence, and
a migration ADR.
