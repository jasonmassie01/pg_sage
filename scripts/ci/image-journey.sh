#!/usr/bin/env bash
# Check startup inside the image. Run wired and browser tests against its
# exact executable, with the test runner owning the PostgreSQL instance.
set -euo pipefail
: "${IMAGE:?provide a built image or a published digest}"
: "${VERSION:?provide the version embedded in the image}"
cd "$(dirname "$0")/../.."
DEMO_IMAGE="$IMAGE" bash scripts/ci/demo.sh
work="$(mktemp -d)"
cid=$(docker create "$IMAGE")
cleanup() {
  docker rm -fv "$cid" >/dev/null
  rm -f "$work/pg_sage"
  rmdir "$work"
}
trap cleanup EXIT
docker cp "$cid:/usr/local/bin/pg_sage" "$work/pg_sage"
bash scripts/ci/smoke-version.sh "$VERSION" "$work/pg_sage"
export JOURNEY_BIN="$work/pg_sage" WIRED_BIN="$work/pg_sage" JOURNEY_RUNS=2
bash e2e/journey/run.sh
