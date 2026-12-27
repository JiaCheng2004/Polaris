#!/usr/bin/env bash
# Publishes the package of the SDK, unless an earlier run has done so. This cannot be undone.
# Usage: npm.sh PACKAGE.tgz
source "$(dirname "$0")/../ci/lib.sh"
[ "$#" -eq 1 ] && [ -f "$1" ] || fail "Expected one package, got: $*"
package="$PWD/$1" # npm takes a path that does not begin with / or . for a repository on GitHub
name="$(jq -r .name sdk/typescript/package.json)"
integrity="sha512-$(openssl dgst -sha512 -binary "$package" | openssl base64 -A)"

published() { npm view "$name@$VERSION" dist.integrity 2>/dev/null || true; }
complete() { [ "$(published)" = "$integrity" ]; }

case "$(published)" in
  "$integrity") echo "$name@$VERSION is published already." ;;
  "") npm publish "$package" --access public --provenance --tag "$CHANNEL" ;;
  *) fail "npm has another package as $name@$VERSION." ;;
esac

retry complete || fail "npm does not show $name@$VERSION."
