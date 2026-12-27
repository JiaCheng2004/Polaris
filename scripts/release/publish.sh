#!/usr/bin/env bash
# Turns the draft on GitHub into the release, when all other channels have it.
source "$(dirname "$0")/../ci/lib.sh"
[[ "$IMAGE" =~ ^ghcr\.io/[^@]+@sha256:[0-9a-f]{64}$ ]] || fail "This does not name an image by its digest: $IMAGE"
# This job has no login at the registry, so it sees what users see.
docker buildx imagetools inspect "$IMAGE" >/dev/null ||
  fail "Not everybody can get $IMAGE." \
    "GitHub makes new packages private: make this one public, and run this job again."
files="$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/blob/$GITHUB_REF_NAME"

{
  # Links to files of the repository do not work on the page of a release.
  ./scripts/release/notes.sh "$VERSION" | sed "s#](\./#]($files/#g"
  cat <<EOF

### Where to get it

- Container image for \`linux/amd64\` and \`linux/arm64\`: \`${IMAGE%@*}:$VERSION\`, digest \`${IMAGE#*@}\`
- Binaries for Linux, macOS and Windows: the files below
- TypeScript client: \`npm install $(jq -r .name sdk/typescript/package.json)@$VERSION\`
- Go client: \`go get github.com/$GITHUB_REPOSITORY/pkg/client@$GITHUB_REF_NAME\`

[How to verify a release]($files/docs/RELEASE_RUNBOOK.md#verify-a-release)
EOF
} >"$work/notes.md"
gh release edit "$GITHUB_REF_NAME" --notes-file "$work/notes.md" --draft=false --latest="$LATEST"
