#!/bin/sh
# Runs a development tool in the version this project uses, for example:
#   scripts/tool.sh golangci-lint run ./...
set -eu

tool="${1:?usage: tool.sh TOOL [ARGUMENT...]}"
shift
case "$tool" in
  actionlint) module=github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 ;;
  cue) module=cuelang.org/go/cmd/cue@v0.18.1 ;;
  gitleaks) module=github.com/zricethezav/gitleaks/v8@v8.30.1 ;;
  go-licenses) module=github.com/google/go-licenses/v2@v2.0.1 ;;
  golangci-lint) module=github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 ;;
  goreleaser) module=github.com/goreleaser/goreleaser/v2@v2.20.6 ;;
  gosec) module=github.com/securego/gosec/v2/cmd/gosec@v2.30.0 ;;
  govulncheck) module=golang.org/x/vuln/cmd/govulncheck@v1.11.0 ;;
  revive) module=github.com/mgechev/revive@v1.17.1 ;;
  vacuum) module=github.com/daveshanley/vacuum@v0.43.2 ;;
  *)
    echo "tool.sh does not know $tool" >&2
    exit 2
    ;;
esac

# Tools that read Go code must be built with the Go version of go.mod, not with the one that
# happens to be installed.
GOTOOLCHAIN="$(cd "$(dirname "$0")/.." && go env GOVERSION)"
export GOTOOLCHAIN
exec go run "$module" "$@"
