#!/usr/bin/env bash
# The Compose files of all stacks are valid. Starts nothing.
source "$(dirname "$0")/lib.sh"

# shellcheck source=scripts/ci/example.env
set -a && source scripts/ci/example.env && set +a
for stack in local prod dev; do
  ./scripts/stack.sh config "$stack" --quiet
done
for file in integration release-smoke; do
  docker compose --project-directory . -f "deployments/docker-compose.$file.yml" config --quiet
done
