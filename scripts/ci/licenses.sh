#!/usr/bin/env bash
# The licences of all dependencies are acceptable, and the notices of the npm packages complete.
source "$(dirname "$0")/lib.sh"

./scripts/tool.sh go-licenses check --logtostderr=false --stderrthreshold=ERROR ./cmd/polaris ./pkg/client

(cd web/console && npm ci --ignore-scripts --no-audit --no-fund)
while IFS='|' read -r project label; do
  node scripts/licenses/npm-notices.mjs --project "$project" --output "$work/notices.txt" --label "$label"
  diff -u "$project/THIRD_PARTY_NOTICES.txt" "$work/notices.txt"
done <<'PROJECTS'
web/console|Polaris Console
sdk/typescript|Polaris TypeScript SDK
PROJECTS
