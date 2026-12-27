#!/usr/bin/env bash
# Runs the integration tests on PostgreSQL, Valkey and S3 in containers that are removed afterwards.
source "$(dirname "$0")/lib.sh"

compose() {
  docker compose --project-name "${INTEGRATION_PROJECT:-polaris-integration}" \
    -f deployments/docker-compose.integration.yml "$@"
}
cleanup() { compose down --volumes --remove-orphans; }
compose up --detach --wait postgres valkey seaweedfs
compose run --rm s3-smoke

export POLARIS_TEST_POSTGRES_DSN="postgres://polaris:polaris@127.0.0.1:${POLARIS_INTEGRATION_POSTGRES_PORT:-55432}/polaris?sslmode=disable"
export POLARIS_TEST_REDIS_URL="redis://127.0.0.1:${POLARIS_INTEGRATION_VALKEY_PORT:-56379}/0"
export POLARIS_TEST_S3_ENDPOINT="http://127.0.0.1:${POLARIS_INTEGRATION_S3_PORT:-58333}"
export POLARIS_TEST_REQUIRE_SERVICES=1 # a test that would be skipped for lack of a service fails
go test -count=1 -race ./tests/integration ./internal/store/cache ./cmd/polaris
