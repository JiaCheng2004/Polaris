#!/usr/bin/env bash
# gosec finds nothing but what config/security/gosec_allowlist.json excuses.
source "$(dirname "$0")/lib.sh"

# securitycheck reads only files of the repository.
mkdir -p tmp
report="$(mktemp "$PWD/tmp/gosec.XXXXXX")"
cleanup() { rm -f "$report"; }

status=0
./scripts/tool.sh gosec -quiet -exclude-generated -exclude-dir=tests -exclude-dir=awstest -fmt=json -out "$report" ./... 2>"$work/log" || status=$?
go run ./scripts/securitycheck -report "$report" -scanner-exit-code "$status" || {
  cat "$work/log" >&2
  exit 1
}
