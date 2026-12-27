#!/usr/bin/env bash
# Decides whether the tag that started release.yml may be released, and tells the other jobs
# its version and channel. Everything here can fail without leaving anything behind.
source "$(dirname "$0")/../ci/lib.sh"
tag="$GITHUB_REF_NAME"
version="${tag#v}"

number='(0|[1-9][0-9]*)'
identifier='(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)'
[ "$GITHUB_REF_TYPE" = tag ] && [[ "$tag" =~ ^v$number\.$number\.$number(-$identifier(\.$identifier)*)?$ ]] ||
  fail "$tag is not a tag of the form vMAJOR.MINOR.PATCH[-PRERELEASE]."

[ "$(git rev-parse "$tag^{commit}")" = "$GITHUB_SHA" ] || fail "$tag has moved since this workflow started."
git fetch --quiet --no-tags origin main
git merge-base --is-ancestor "$GITHUB_SHA" FETCH_HEAD || fail "The commit of $tag is not part of main."

object="$(gh api "repos/$GITHUB_REPOSITORY/git/ref/tags/$tag" --jq '.object | select(.type == "tag") | .sha')"
[ -n "$object" ] || fail "$tag is not an annotated tag."
[ "$(gh api "repos/$GITHUB_REPOSITORY/git/tags/$object" --jq .verification.verified)" = true ] ||
  fail "$tag has no signature that GitHub can verify."

if draft="$(gh release view "$tag" --json isDraft --jq .isDraft 2>&1)"; then
  [ "$draft" = true ] || fail "$tag has been released already. Release a new version instead."
elif [ "$draft" != "release not found" ]; then
  fail "Cannot tell whether $tag has been released already: $draft"
fi

# A test compares this version with those of the other packages and of the contracts.
package="$(jq -r .name sdk/typescript/package.json)"
[ "$(jq -r .version sdk/typescript/package.json)" = "$version" ] || fail "The packages do not have the version $version."
./scripts/release/notes.sh "$version" >/dev/null

# npm lets a workflow publish only packages that exist already.
npm view "$package" name >/dev/null ||
  fail "$package does not exist on npm yet. docs/RELEASE_RUNBOOK.md explains how to prepare the first release."

# Only the highest version becomes what "npm install" and GitHub offer by default.
highest="$(git tag --list 'v*' | sed '/-/d' | sort -V | tail -n 1)"
latest=false channel=maintenance
case "$tag" in
  *-*) channel=next ;;
  "$highest") latest=true channel=latest ;;
esac
printf '%s\n' "version=$version" "latest=$latest" "channel=$channel" | tee -a "$GITHUB_OUTPUT"
