#!/usr/bin/env bash
# Every file states its copyright and licence (https://reuse.software).
source "$(dirname "$0")/lib.sh"
python_tools requirements-compliance.txt
reuse lint
