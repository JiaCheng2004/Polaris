#!/usr/bin/env bash
# The generated types of the TypeScript SDK are those of the OpenAPI document.
source "$(dirname "$0")/lib.sh"
cd sdk/typescript
npm ci --no-audit --no-fund
POLARIS_GENERATED_DIR="$work/generated" npm run --silent generate
diff -ru src/generated "$work/generated" ||
  fail "The generated types are out of date. Run npm run generate in sdk/typescript."
