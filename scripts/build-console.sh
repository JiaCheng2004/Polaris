#!/usr/bin/env bash
# Builds the console and copies it to where `go build -tags console` embeds it. Git ignores the copy.
set -euo pipefail
cd "$(dirname "$0")/.."
assets="$PWD/internal/console/dist"

cd web/console
npm ci --no-audit --no-fund
npm run build
mkdir -p dist/legal
cp LICENSE NOTICE THIRD_PARTY_NOTICES.txt dist/legal/

find "$assets" -mindepth 1 ! -name .gitkeep -delete
cp -R dist/. "$assets/"
