#!/usr/bin/env bash
set -euo pipefail

dist=sidecar/internal/api/dist
test -s "$dist/index.html"
git add -f -A -- "$dist"
git diff --cached --binary --no-renames -- "$dist" >"$RUNNER_TEMP/dist.patch"
cd "$RUNNER_TEMP"
test -s dist.patch
gzip -n dist.patch
sha256sum dist.patch.gz >dist.patch.gz.sha256
