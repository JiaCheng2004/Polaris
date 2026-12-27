#!/usr/bin/env bash
# No known vulnerability can be reached from the Go code or is in the locked Python tools.
# The npm packages are audited where they are installed.
source "$(dirname "$0")/lib.sh"

./scripts/tool.sh govulncheck ./...
python_tools requirements-security.txt
for requirements in requirements-*.txt; do
  pip-audit --disable-pip --require-hashes --requirement "$requirements"
done
