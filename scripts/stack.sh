#!/usr/bin/env bash
# Usage: scripts/stack.sh COMMAND [STACK] [ARGUMENT...]
#
# Runs one of the Compose stacks. Arguments go to docker compose.
#
#   up         build and start the stack in the background, and wait until it is ready
#   down       stop and remove it; with --volumes also its data
#   restart    down, then up
#   logs, ps   follow its logs, or list its containers
#   run        run one service, for example: run prod polaris --migrate
#   bootstrap  create the project of the dev stack and its API key
#   config     show the complete Compose file; with --quiet only check it
#
# Stacks: local (SQLite, no authentication; the default), dev (the production configuration with
# all its services) and prod (the gateway alone). STACK=dev selects one, too. The variables come
# from the shell or from .env, see .env.example.
set -euo pipefail
cd "$(dirname "$0")/.."

command="${1:-help}"
shift || true
stack="${STACK:-local}"
case "${1:-}" in
  local | dev | prod)
    stack="$1"
    shift
    ;;
esac
case "$stack" in
  local | dev) file="deployments/docker-compose.$stack.yml" ;;
  prod) file=deployments/docker-compose.yml ;;
  *)
    echo "There is no stack $stack, only local, dev and prod." >&2
    exit 2
    ;;
esac

compose() {
  docker compose --project-directory . --project-name "${COMPOSE_PROJECT_NAME:-polaris}-$stack" --file "$file" "$@"
}

# start says why the gateway does not run, which can also keep other services from starting.
start() {
  if [ $# -gt 0 ]; then
    compose up --build --detach "$@"
    return
  fi
  compose build
  if compose up --detach && compose up --detach --wait --wait-timeout 90 polaris >/dev/null 2>&1; then
    echo "Polaris is ready at http://$(compose port polaris 8080)."
    return
  fi
  compose logs --no-color --no-log-prefix polaris | grep -v '"level":"INFO"' | tail -n 12 >&2 || true
  echo "Polaris is not ready. The end of its log is above." >&2
  exit 1
}

case "$command" in
  up) start "$@" ;;
  # Also the services that only a profile starts.
  down | ps) compose --profile "*" "$command" "$@" ;;
  logs) compose --profile "*" logs --follow "$@" ;;
  config) compose --profile "*" config "$@" ;;
  run) compose run --build --rm "$@" ;;
  restart)
    compose --profile "*" down
    start "$@"
    ;;
  bootstrap)
    [ "$stack" = dev ] || {
      echo "docs/AUTHENTICATION.md explains how to create projects in production." >&2
      exit 2
    }
    mkdir -p tmp/bootstrap
    compose run --build --rm --user "$(id -u):$(id -g)" bootstrap "$@"
    echo "The administrator's API key is in tmp/bootstrap/project-admin.json."
    ;;
  help | --help | -h) sed -n '2,/^set/{s/^# \{0,1\}//;/^set/!p;}' "$0" ;;
  *)
    echo "There is no command $command, see scripts/stack.sh help." >&2
    exit 2
    ;;
esac
