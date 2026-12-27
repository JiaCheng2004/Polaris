#!/usr/bin/env bash
# Starts an image without root and with a read-only file system, and waits for its pages.
# Usage: image-smoke.sh IMAGE USER PORT=PATH...
source "$(dirname "$0")/lib.sh"
image="$1" user="$2"
shift 2

actual="$(docker image inspect --format '{{.Config.User}}' "$image")"
[ "$actual" = "$user" ] || fail "$image runs as ${actual:-root} instead of $user."

ports=()
for port in $(printf '%s\n' "${@%%=*}" | sort -u); do ports+=(--publish "127.0.0.1::$port"); done
container="$(docker run --detach --read-only --tmpfs /tmp --tmpfs /var/lib/polaris:uid=65532 \
  --cap-drop ALL --security-opt no-new-privileges:true "${ports[@]}" \
  --env OPENAI_API_KEY=placeholder "$image")" # all that the README asks for
cleanup() { docker rm --force "$container" >/dev/null; }

for page; do
  address="$(docker port "$container" "${page%%=*}/tcp")"
  curl --silent --show-error --fail --output /dev/null --retry 30 --retry-delay 1 --retry-all-errors \
    "http://$address${page#*=}" || {
    docker logs "$container"
    fail "$image does not answer ${page#*=} on port ${page%%=*}."
  }
done
