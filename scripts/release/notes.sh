#!/usr/bin/env bash
# Prints what CHANGELOG.md says about a version. Usage: notes.sh VERSION
source "$(dirname "$0")/../ci/lib.sh"
awk -v heading="## [$1]" '
  index($0, heading) == 1 { found = 1; next }
  found && (/^## / || /^\[[^]]+\]: /) { exit }
  found && (text || NF) { text = 1; print }
  END { exit !text }
' CHANGELOG.md || fail "CHANGELOG.md has no notes for version $1."
