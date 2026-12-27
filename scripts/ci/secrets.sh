#!/usr/bin/env bash
# No secrets in the history, nor in the files that a commit of the working tree would contain.
source "$(dirname "$0")/lib.sh"
[ "$(git rev-parse --is-shallow-repository)" = false ] ||
  fail "The secret scan needs the complete history. Run: git fetch --unshallow"

./scripts/tool.sh gitleaks git --config .gitleaks.toml --no-banner --redact --log-opts=--all .

mkdir "$work/tree"
copy_files "$work/tree" --cached --others --exclude-standard
./scripts/tool.sh gitleaks dir --config .gitleaks.toml --no-banner --redact --max-target-megabytes 50 "$work/tree"
