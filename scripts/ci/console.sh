#!/usr/bin/env bash
# Checks and builds the console.
source "$(dirname "$0")/lib.sh"
cd web/console
npm ci
npm audit --audit-level=high
npm test
npm run build # checks the types, too
