#!/usr/bin/env bash
# Migrates and starts the production image with its services. The public listener answers
# /health only; readiness and metrics stay on the private one.
source "$(dirname "$0")/lib.sh"
export PRODUCTION_SMOKE_PORT="${PRODUCTION_SMOKE_PORT:-18082}"

compose() {
  docker compose --project-directory . --project-name polaris-production-smoke \
    -f deployments/docker-compose.release-smoke.yml "$@"
}
cleanup() { compose down --volumes --remove-orphans; }

compose build polaris
compose up --detach --wait postgres valkey seaweedfs
compose run --rm --no-deps polaris --migrate
compose up --detach --wait --wait-timeout 90 polaris || {
  compose ps
  compose logs --no-color polaris
  exit 1
}

for expected in /health=200 /ready=404 /metrics=404; do
  actual="$(curl --silent --output /dev/null --write-out '%{http_code}' "http://127.0.0.1:$PRODUCTION_SMOKE_PORT${expected%=*}")"
  [ "$actual" = "${expected#*=}" ] || fail "${expected%=*} answered $actual instead of ${expected#*=}."
done
