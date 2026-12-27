#!/usr/bin/env bash
# Verifies the files of the draft in the way that docs/RELEASE_RUNBOOK.md tells users to.
source "$(dirname "$0")/../ci/lib.sh"
gh release download "$GITHUB_REF_NAME" --dir "$work/files"
cd "$work/files"
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "$GITHUB_SERVER_URL/$GITHUB_WORKFLOW_REF" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
sha256sum --check checksums.txt
