#!/bin/sh
# Collects the licences of Polaris and of the Go modules in it in the given directory.
# The image build runs this, too, and has no other shell than sh.
set -eu
cd "$(dirname "$0")/.."
bundle="${1:?usage: license-bundle.sh DIRECTORY}"

rm -rf "$bundle"
mkdir -p "$bundle/go"
cp -R LICENSE NOTICE LICENSES "$bundle/"

# Without the first two options the tool names every file of every module.
set -- --logtostderr=false --stderrthreshold=ERROR ./cmd/polaris ./pkg/client
./scripts/tool.sh go-licenses report "$@" >"$bundle/go/DEPENDENCIES.csv"
./scripts/tool.sh go-licenses save "$@" --save_path="$bundle/go/licenses"
