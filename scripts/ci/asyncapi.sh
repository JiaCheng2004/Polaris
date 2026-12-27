#!/usr/bin/env bash
# The AsyncAPI document is valid.
source "$(dirname "$0")/lib.sh"
cd tools/contracts
npm ci --ignore-scripts --no-audit --no-fund
npm audit --audit-level=high
node validate-asyncapi.mjs ../../spec/asyncapi/polaris.v1.yaml
