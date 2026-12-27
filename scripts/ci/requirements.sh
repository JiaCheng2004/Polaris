#!/usr/bin/env bash
# Every requirements-*.txt is what pip-compile makes of its requirements-*.in.
# With --write the files are brought up to date; delete one first to upgrade all it contains.
source "$(dirname "$0")/lib.sh"
python_tools requirements-lock.txt

cp requirements-*.in requirements-*.txt "$work/"
changed=()
for input in requirements-*.in; do
  output="${input%.in}.txt"
  (cd "$work" && pip-compile --quiet --generate-hashes --allow-unsafe --strip-extras --output-file="$output" "$input")
  if ! cmp -s "$output" "$work/$output"; then
    changed+=("$output")
    [ "${1:-}" = --write ] || diff -u "$output" "$work/$output" || true
  fi
done

if [ "${1:-}" = --write ]; then
  for output in ${changed[@]+"${changed[@]}"}; do cp "$work/$output" "$output"; done
elif [ "${#changed[@]}" -gt 0 ]; then
  fail "Lock files do not match their inputs: ${changed[*]}. Run scripts/ci/requirements.sh --write."
fi
