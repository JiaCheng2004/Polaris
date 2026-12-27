#!/usr/bin/env bash
# Workflows, shell scripts and container files: correct, safe, and pinned to exact contents.
source "$(dirname "$0")/lib.sh"
python_tools requirements-tools.txt

./scripts/tool.sh actionlint # finds shellcheck in PATH and applies it to the workflows' own scripts
find scripts examples -name node_modules -prune -o -name '*.sh' -print0 |
  xargs -0 shellcheck --external-sources --source-path=SCRIPTDIR
zizmor --persona=regular --min-severity=low .

# zizmor checks the pins of the workflows. These are the other files that name images.
awk '
  FNR == 1 { delete stages }
  /^# syntax=/ { image = substr($1 $2, 9) }
  /^FROM / { image = $2 ~ /^--/ ? $3 : $2; if ($(NF - 1) == "AS") stage = $NF }
  /^ *image: / { image = $2 }
  image != "" {
    if (!(image in stages) && image !~ /@sha256:[0-9a-f]+$/) { print FILENAME ": " image; unpinned = 1 }
    if (stage != "") stages[stage] = 1
    image = stage = ""
  }
  END { exit unpinned }
' deployments/Dockerfile web/console/Dockerfile deployments/*.yml >&2 || fail "Images must be pinned by digest."
