#!/usr/bin/env bash
# The examples compile, and the curl example works against a gateway.
source "$(dirname "$0")/lib.sh"
go test -count=1 ./examples/... ./tests/contract -run '^TestCurlExample'
cd sdk/typescript
npm ci --ignore-scripts --no-audit --no-fund
./node_modules/.bin/tsc --noEmit -p ../../examples/typescript/tsconfig.json
