#!/usr/bin/env bash
# The image of a release. Its tags, the version and the commit, never move: they are applied last,
# when the digest has been scanned, signed and attested.
#   image.sh describe             its name and dates, and its digest if an earlier run has tagged it
#   image.sh publish NAME@DIGEST  verifies the image as a user does, and applies the tags
source "$(dirname "$0")/../ci/lib.sh"
name="ghcr.io/$(tr '[:upper:]' '[:lower:]' <<<"$GITHUB_REPOSITORY")"

# digest_of TAG [PATTERN] prints the digest of a tag, or nothing if the registry says that there is
# no such tag, or answers with an error of this pattern.
digest_of() {
  if ! docker buildx imagetools inspect "$name:$1" --format '{{.Manifest.Digest}}' 2>"$work/error"; then
    grep -Eqi "manifest unknown|name unknown|not found${2:+|$2}" "$work/error" ||
      fail "Cannot tell whether $name:$1 exists:" "$(cat "$work/error")"
  fi
}

case "$1" in
  describe)
    # Before the first release the package does not exist, and GitHub may deny access to it.
    # If the tag exists nevertheless, "publish" refuses to move it.
    digest="$(digest_of "$VERSION" 'forbidden|denied')"
    printf '%s\n' "name=$name" "digest=$digest" \
      "created=$(git show --no-patch --format=%cI "$GITHUB_SHA")" \
      "epoch=$(git show --no-patch --format=%ct "$GITHUB_SHA")" | tee -a "$GITHUB_OUTPUT"
    ;;
  publish)
    image="$2"
    [[ "$image" =~ ^"$name"@sha256:[0-9a-f]{64}$ ]] || fail "This is not a digest of $name: $image"
    cosign verify "$image" \
      --certificate-identity "$GITHUB_SERVER_URL/$GITHUB_WORKFLOW_REF" \
      --certificate-oidc-issuer https://token.actions.githubusercontent.com >/dev/null
    # An image that was built from another commit fails here, even if it has the tag of the version.
    retry 2 gh attestation verify "oci://$image" --repo "$GITHUB_REPOSITORY" \
      --signer-workflow "$GITHUB_REPOSITORY/.github/workflows/release.yml" \
      --source-ref "$GITHUB_REF" --source-digest "$GITHUB_SHA" --deny-self-hosted-runners

    for tag in "$VERSION" "sha-$GITHUB_SHA"; do
      current="$(digest_of "$tag")"
      [ -z "$current" ] || [ "$name@$current" = "$image" ] || fail "$name:$tag names $current already."
    done
    # The version first: a repeated run looks for it to find out whether the image exists.
    for tag in "$VERSION" "sha-$GITHUB_SHA"; do
      docker buildx imagetools create --tag "$name:$tag" "$image"
    done
    ;;
esac
