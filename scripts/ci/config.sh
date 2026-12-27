#!/usr/bin/env bash
# The shipped configurations satisfy the CUE schema and name only known, verified models.
source "$(dirname "$0")/lib.sh"

files=()
while IFS= read -r file; do files+=("$file"); done < <(
  git ls-files --cached --others --exclude-standard 'config/*.yaml' 'config/**/*.yaml' 'deployments/*.yaml' | sort -u |
    while IFS= read -r file; do [ ! -f "$file" ] || echo "$file"; done
)
./scripts/tool.sh cue vet -c -d '#Config' ./schema/cue/polaris.config.cue "${files[@]}"

# shellcheck source=scripts/ci/example.env
set -a && source scripts/ci/example.env && set +a
go build -o "$work/polaris" ./cmd/polaris
# The published image has its configuration next to these directories.
mkdir "$work/image" && cp -R config/providers config/routing deployments/polaris.edge.yaml "$work/image/"
for config in config/polaris.yaml config/polaris.example.yaml config/polaris.live-smoke.yaml "$work/image/polaris.edge.yaml"; do
  echo "== $config"
  "$work/polaris" --config "$config" --verify-models
done
