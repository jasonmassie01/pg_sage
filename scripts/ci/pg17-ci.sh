#!/usr/bin/env bash
# Supplemental evidence only. The candidate's own CI still determines qualification.
set -euo pipefail
umask 077
[[ $GITHUB_ACTIONS == true && $RUNNER_ENVIRONMENT == github-hosted && $RUNNER_OS == Linux ]]
[[ $GITHUB_REPOSITORY == jasonmassie01/pg_sage && $GITHUB_EVENT_NAME == push ]]
[[ $GITHUB_REF == refs/heads/codex/pg19-snapshot-c2 && $PWD == "$GITHUB_WORKSPACE/candidate" ]]
[[ $GITHUB_RUN_ID =~ ^[0-9]+$ && $GITHUB_RUN_ATTEMPT =~ ^[0-9]+$ ]]
[[ $TARGET =~ ^[0-9a-f]{40}$ && $(git rev-parse HEAD) == "$TARGET" ]]
[[ $(git -C ../helper rev-parse HEAD) == "$GITHUB_SHA" ]]
echo "PG17_TARGET $TARGET helper=$GITHUB_SHA attempt=$GITHUB_RUN_ATTEMPT"
readonly run=astra-pg17-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT
readonly image=ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg17-r2
ids=()
tagged=0

guard() {
  local free
  free=$(df -Pk / . "$RUNNER_TEMP" | awk 'NR==2 || (NR>2 && $4<n) {n=$4} END {print n}')
  echo "PG17_DISK $1 available_KiB=$free"
  [[ $free =~ ^[0-9]+$ && $free -ge 4194304 ]]
}

cleanup() {
  local status=$? id left
  trap - EXIT
  for id in "${ids[@]}"; do
    if [[ $(docker inspect -f '{{index .Config.Labels "astra.owner"}}' "$id") == "$run" ]]
    then
      docker rm -fv "$id" >/dev/null || status=2
    else
      status=2
    fi
  done
  left=$(docker ps -aq --filter "label=astra.owner=$run") || status=2
  [[ -z $left ]] || status=2
  if (( tagged )); then docker image rm --no-prune "$run" >/dev/null || status=2; fi
  echo "PG17_END status=$status"
  exit "$status"
}

trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
guard image
docker pull -q "$image"
docker tag "$image" "$run"
tagged=1
POSTGRES_PASSWORD=$(openssl rand -hex 24)
printf '::add-mask::%s\n' "$POSTGRES_PASSWORD"
export POSTGRES_PASSWORD
for port in 56051 56052; do
  guard "$port"
  id=$(docker run --pull=never --rm -d --name "$run-$port" --label "astra.owner=$run" \
    --tmpfs /var/lib/postgresql/data:rw,size=3072m,mode=1777 --shm-size=256m \
    -p "127.0.0.1:$port:5432" -e POSTGRES_PASSWORD "$run")
  ids+=("$id")
  [[ $(docker port "$id" 5432/tcp) == "127.0.0.1:$port" ]]
  bash scripts/ci/verify-test-postgres.sh "$id" 17
done
export PGHOST=127.0.0.1 PGPORT=56051 PGUSER=postgres PGDATABASE=postgres
export PGPASSWORD="$POSTGRES_PASSWORD"
unset POSTGRES_PASSWORD
url="postgres://$PGUSER:$PGPASSWORD@$PGHOST"
export SAGE_TEST_DATABASE_URL="$url:56051/postgres?sslmode=disable"
export SAGE_TEST_EXCLUSIVE_URL="$url:56052/postgres?sslmode=disable"

# Keep free-form test output on the temporary runner, including retry excerpts.
unset GITHUB_STEP_SUMMARY
retry_report() {
  awk '/SKIP|TODO|PENDING/ {markers++}
    /^go-test-retry: [0-9]+ flaky,/ {print}
    END {print "PG17_RETRY_MARKERS", markers+0}'
}

first_attempt() {
  local suite=$1 rc=$2 raw=../$1.json file=$RUNNER_TEMP/first-$1.json
  echo "PG17_FIRST $suite code=$rc"
  grep -cE 'SKIP|TODO|PENDING' "$raw" "$raw.err" || [[ $? == 1 ]] || return 1
  node ../scripts/ci/first-attempt.mjs < "$raw" "../$suite.packages" "$file" || return 1
  jq -r '"verifiedFirstPass=\(.verifiedFirstPass)", (.packages | to_entries[] |
    select(.value.state != "pass" and .value.state != "skip") |
    [.key, .value.state, .value.failed[]] | @tsv)' "$file" || return 1
  if (( rc == 0 )); then
    node ../scripts/ci/go-test-stream.mjs "$raw" "../$suite.packages" || return 1
  fi
}

unit() {
  local status=0
  go list -race -tags=integration \
    -f '{{.ImportPath}} {{len .TestGoFiles}} {{len .XTestGoFiles}}' \
    ./... > ../unit.packages || return 1
  go test ./... -race -cover -tags=integration -count=1 -timeout 2400s \
    -p 3 -parallel 6 -json \
    > ../unit.json 2> ../unit.json.err || status=$?
  first_attempt unit "$status" || return 1
  if (( status == 1 )); then
    guard unit-retry || return 1
    node ../scripts/ci/go-test-retry.mjs ../unit.json --label 'unit and integration' \
      --packages ../unit.packages \
      --quarantine .flaky-quarantine -- -race -tags=integration -timeout 1200s | retry_report
  else
    return "$status"
  fi
}

e2e() {
  local status=0
  go list -tags=e2e -f '{{.ImportPath}} {{len .TestGoFiles}} {{len .XTestGoFiles}}' \
    ./e2e > ../e2e.packages || return 1
  go test ./e2e -cover -tags=e2e -count=1 -timeout 900s -json \
    > ../e2e.json 2> ../e2e.json.err || status=$?
  first_attempt e2e "$status" || return 1
  if (( status == 1 )); then
    guard e2e-retry || return 1
    node ../scripts/ci/go-test-retry.mjs ../e2e.json --label 'sidecar e2e' \
      --packages ../e2e.packages \
      --quarantine .flaky-quarantine -- -tags=e2e -timeout 900s | retry_report
  else
    return "$status"
  fi
}

cd sidecar
failed=0
for suite in unit e2e; do
  guard "$suite"
  code=0
  "$suite" || code=$?
  echo "PG17_RESULT $suite code=$code"
  (( code == 0 )) || failed=1
done
guard gates
skip=0
cover=0
cat ../unit.json ../e2e.json | go run ./cmd/skipbudget -pg 17 \
  -require 'internal/alerting TestEvaluate_.*' \
  -require 'internal/notify TestPhase2_(ProcessRule|LoadChannel|LoadMatchingRules)_.*' \
  || skip=$?
go run ./cmd/covfloor < ../unit.json || cover=$?
echo "PG17_GATES skipbudget=$skip covfloor=$cover"
(( skip == 0 && cover == 0 )) || failed=1
exit "$failed"
