#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
export PYTHONDONTWRITEBYTECODE=1
export JOURNEY_BIN="${JOURNEY_BIN:-${WIRED_BIN:-}}"
if [[ -z "${JOURNEY_BIN:-}" ]]; then
  (cd sidecar/web && npm ci --no-audit --no-fund && npx vite build)
  filename=pg_sage
  if command -v cygpath >/dev/null; then filename=pg_sage.exe; fi
  (cd sidecar && CGO_ENABLED=1 go build -o "$filename" ./cmd/pg_sage_sidecar)
  export JOURNEY_BIN="$PWD/sidecar/$filename"
  if command -v cygpath >/dev/null; then
    export JOURNEY_BIN="$(cygpath -w "$JOURNEY_BIN")"
  fi
fi
export WIRED_BIN="${WIRED_BIN:-$JOURNEY_BIN}"
python -m pip install -r e2e/journey/requirements.txt
if [[ "${GITHUB_ACTIONS:-}" == true && "${RUNNER_OS:-}" == Linux ]]; then
  python -m playwright install --with-deps chromium
else
  python -m playwright install chromium
fi
python e2e/journey/runner.py "$@"
