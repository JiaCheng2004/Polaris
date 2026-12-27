#!/usr/bin/env bash
# Builds the documentation site into the given directory. Broken links are errors.
source "$(dirname "$0")/lib.sh"
python_tools requirements-docs.txt
mkdocs build --strict --site-dir "$PWD/${1:-site}"
