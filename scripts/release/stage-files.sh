#!/usr/bin/env bash
# Puts the files that every release archive contains next to the binary into .release/archive.
# Only files under version control: a checkout may also hold local settings and credentials.
source "$(dirname "$0")/../ci/lib.sh"
stage=.release/archive

rm -rf "$stage"
mkdir -p "$stage"
copy_files "$stage" -- \
  CHANGELOG.md CODE_OF_CONDUCT.md GOVERNANCE.md LICENSE LICENSES NOTICE README.md README.zh-CN.md SECURITY.md SUPPORT.md \
  config/polaris.yaml config/polaris.example.yaml config/provider-manifests config/providers \
  config/routing/example.yaml config/routing/local.yaml \
  docs schema spec
./scripts/license-bundle.sh "$stage/legal"
