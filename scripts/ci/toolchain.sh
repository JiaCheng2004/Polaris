#!/usr/bin/env bash
# The installed Go, Node and Python are the versions of .tool-versions, and every other place
# that has to name one of these versions names the same.
source "$(dirname "$0")/lib.sh"

declared() { awk -v tool="$1" '$1 == tool { print $2 }' .tool-versions; }
go_version="$(declared golang)"
node_version="$(declared nodejs)"
python_version="$(declared python)"

problems=()
expect() { # what, actual, expected
  [ "$2" = "$3" ] || problems+=("  $1: ${2:-nothing} (expected $3)")
}

expect "go.mod" "$(go list -m -f '{{.GoVersion}}')" "$go_version"
for file in deployments/Dockerfile web/console/Dockerfile; do
  while IFS= read -r version; do
    expect "$file, golang image" "$version" "$go_version"
  done < <(sed -nE 's/^FROM .*golang:([0-9.]+).*/\1/p' "$file")
  while IFS= read -r version; do
    expect "$file, node image" "$version" "$node_version"
  done < <(sed -nE 's/^FROM .*node:([0-9.]+).*/\1/p' "$file")
done
expect "installed Go" "$(go env GOVERSION)" "go$go_version"
expect "installed Node" "$(node --version)" "v$node_version"
expect "installed Python" "$("${PYTHON:-python3}" -c 'import platform; print(platform.python_version())')" "$python_version"

[ "${#problems[@]}" -eq 0 ] || fail "Tool versions do not match .tool-versions:" "${problems[@]}" \
  "Install the declared versions with mise or asdf, or point PYTHON at the right interpreter."
