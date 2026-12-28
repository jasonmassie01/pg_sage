#!/usr/bin/env bash
# Dry-run both entry points with no Docker, Go, database or network access.
# Concurrency and server ownership are covered by the lifecycle tests.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
suite="$here/local-linux-suite.sh"
fixture="$here/full-surface-fixture.sh"
id=$(printf 'sha256:%064d' 19)
out="$here/../../../astra-unwritten-$$"
export LOCAL_SUITE_DRY_RUN=1 PG_SAGE_E2E_DRY_RUN=1

docker() {
  case "$1 $2" in
    "container inspect") return 1 ;;
    "image inspect") echo "$3" ;;
    *) echo "unexpected command: docker $*" >&2; return 99 ;;
  esac
}
timeout() { [[ $* == "30 docker info" ]]; }
go() { return 99; }
export -f docker timeout go

failures=0
expect() {
  local want=$1 text=$2 name=$3 got=0 body
  shift 3
  body=$("$@" 2>&1) || got=$?
  if [[ $got == "$want" && $body == *"$text"* ]]; then
    echo "PASS $name"
  else
    echo "FAIL $name: exit $got, wanted $want with '$text', got: $body" >&2
    failures=$((failures+1))
  fi
}

for bad in '' 'postgres:19' 'sha256:abc' 'sha256:/bad' "$id-1"; do
  export PG_IMAGE_19=$bad PG_SAGE_E2E_IMAGE=$bad
  expect 2 'PG_IMAGE_19 must be a local image ID' "suite rejects '$bad'" \
    bash "$suite" "$out" 19
  expect 2 'PG_SAGE_E2E_IMAGE must be a local image ID' "fixture rejects '$bad'" \
    bash "$fixture" 19
done

export PG_IMAGE_19=$id PG_SAGE_E2E_IMAGE=$id
expect 0 "image=$id" 'suite uses local PG19' bash "$suite" "$out" 19
expect 0 'valid for PostgreSQL 19' 'fixture uses local PG19' bash "$fixture" 19
expect 2 "unknown PostgreSQL major '20'" 'suite rejects 20' bash "$suite" "$out" 20
expect 2 'must be one of' 'fixture rejects 20' bash "$fixture" 20
expect 0 'image=improve-pg:14' 'legacy PG14 retained' bash "$suite" "$out" 14
expect 0 'valid for PostgreSQL 18' 'legacy PG18 retained' bash "$fixture" 18
[[ $failures == 0 ]]
