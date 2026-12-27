#!/usr/bin/env bash
# Two builds of one commit give the same archives, and these contain nothing but the binary,
# licences and files under version control.
source "$(dirname "$0")/lib.sh"

# A file that must not get into an archive, in a directory of which other files do.
private=config/providers/.release-check.local.yaml
cleanup() { rm -f "$private"; }
echo 'secret: true' >"$private"

build() { ./scripts/tool.sh goreleaser release --snapshot --clean --skip=publish,sign,sbom; }
mkdir -p .release/npm
build
cp dist/checksums.txt "$work/first"
build
diff -u "$work/first" dist/checksums.txt || fail "The archives of one commit differ."

git ls-files | LC_ALL=C sort >"$work/tracked"
for archive in dist/*.tar.gz dist/*.zip; do
  case "$archive" in
    *.zip) unzip -Z1 "$archive" ;;
    *) tar -tzf "$archive" ;;
  esac | grep -v '/$' | LC_ALL=C sort >"$work/files"
  others="$(LC_ALL=C comm -23 "$work/files" "$work/tracked" | grep -vE '^(polaris(\.exe)?$|legal/)' || true)"
  [ -z "$others" ] || fail "$archive contains files that are not under version control:" "$others"
  for file in LICENSE NOTICE README.md config/polaris.yaml docs/CONFIGURATION.md legal/go/DEPENDENCIES.csv; do
    grep -Fxq "$file" "$work/files" || fail "$archive has no $file."
  done
done
