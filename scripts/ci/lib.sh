# shellcheck shell=bash
# Sourced by the scripts of this directory and of scripts/release: they run from the root of the
# repository, stop at the first error, and lose their temporary files in $work when they end.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

# Scripts that leave more behind than files in $work define this function anew.
cleanup() { :; }
work="$(mktemp -d)"
trap 'cleanup || true; rm -rf "${work:?}"' EXIT

fail() {
  printf '%s\n' "$@" >&2
  exit 1
}

# copy_files copies into a directory what `git ls-files` lists with the other arguments. Files that
# git still knows but that are deleted are left out.
copy_files() {
  local target="$1"
  shift
  git ls-files -z "$@" | while IFS= read -r -d '' file; do
    [ ! -f "$file" ] || printf '%s\0' "$file"
  done | tar --null -T - -cf - | tar -xf - -C "$target"
}

# retry MINUTES COMMAND... repeats a command that asks a service for something it may not know yet.
retry() {
  local end=$((SECONDS + $1 * 60))
  shift
  until "$@"; do
    [ "$SECONDS" -lt "$end" ] || return 1
    sleep 10
  done
}

# python_tools puts the tools of a lock file first in PATH, in an environment of their own.
python_tools() {
  "${PYTHON:-python3}" -m venv "$work/venv"
  export PATH="$work/venv/bin:$PATH"
  pip install --quiet --disable-pip-version-check --no-cache-dir --require-hashes --requirement "$1"
}
