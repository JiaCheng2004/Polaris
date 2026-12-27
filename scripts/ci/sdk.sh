#!/usr/bin/env bash
# Checks the TypeScript SDK and packs it, into the given directory if there is one. An application
# can install the package and load it as an ES module and as a CommonJS module, and the examples of
# its README compile with strict settings.
source "$(dirname "$0")/lib.sh"
output="$(mkdir -p "${1:-$work/package}" && cd "${1:-$work/package}" && pwd)"

cd sdk/typescript
sdk="$PWD"
npm ci
npm audit --audit-level=high
npm run typecheck
npm test
npm run build
name="$(jq -r .name package.json)"
package="$output/$(npm pack --silent --pack-destination "$output")"

tar -tzf "$package" >"$work/files"
for file in LICENSE NOTICE README.md THIRD_PARTY_NOTICES.txt; do
  grep -Fxq "package/$file" "$work/files" || fail "The package has no $file."
done

mkdir "$work/app" && cd "$work/app"
npm init --yes >/dev/null
npm install --ignore-scripts --no-audit --no-fund "$package"
check="if (typeof PolarisClient !== 'function') process.exit(1)"
node --input-type=module -e "import { PolarisClient } from '$name'; $check"
node --input-type=commonjs -e "const { PolarisClient } = require('$name'); $check"

# Without the types of browsers, which applications of Node.js do not have.
node "$sdk/scripts/readme-examples.mjs" >examples.mts
"$sdk/node_modules/.bin/tsc" --noEmit --strict --exactOptionalPropertyTypes --noUncheckedIndexedAccess \
  --verbatimModuleSyntax --skipLibCheck false --target es2022 --lib es2022 --module nodenext \
  --typeRoots "$sdk/node_modules/@types" --types node examples.mts
