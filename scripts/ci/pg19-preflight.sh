#!/usr/bin/env bash
set -euo pipefail
[[ $GITHUB_ACTIONS == true && $RUNNER_ENVIRONMENT == github-hosted && $1 =~ ^1[4-9]$ ]]
[[ $GITHUB_REPOSITORY == jasonmassie01/pg_sage && $GITHUB_SHA == "$(git rev-parse HEAD)" ]]
pg=$1
run=astra-preflight-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-$pg
out=$RUNNER_TEMP/results
mkdir "$out"
guard() {
  local free
  free=$(df -Pk / | awk 'NR==2 {print $4}')
  echo "PREFLIGHT_DISK $1 $free"
  [[ $free =~ ^[0-9]+$ && $free -ge 12582912 ]]
}
names=()
volumes=()
cleanup() {
  local status=$? id
  trap - EXIT
  for id in "${names[@]}"; do
    if [[ $(docker inspect -f '{{index .Config.Labels "astra.owner"}}' "$id") == "$run" ]]
    then
      docker rm -fv "$id" >/dev/null || status=2
    else
      status=2
    fi
  done
  for v in "${volumes[@]}"; do
    owner=$(docker volume inspect -f '{{index .Labels "astra.owner"}}' "$v")
    if [[ $owner == "$run" ]]; then
      docker volume rm "$v" >/dev/null || status=2
    else
      status=2
    fi
  done
  if docker image inspect "$run" >/dev/null 2>&1; then
    docker image rm --no-prune "$run" >/dev/null || status=2
  fi
  echo "PREFLIGHT_END $pg status=$status"
  exit "$status"
}
trap cleanup EXIT
guard image
data=/var/lib/postgresql
if ((pg == 19)); then
  docker build -q -t "$run" -f scripts/ci/pg19/Dockerfile scripts/ci/images
else
  if ((pg < 18)); then data+=/data; fi
  base=ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg${pg}-r2
  docker pull -q "$base"
  docker tag "$base" "$run"
fi
for port in 56051 56052; do
  guard "$port"
  v="$run-$port-data"
  if docker volume inspect "$v" >/dev/null 2>&1; then exit 2; fi
  docker volume create --label "astra.owner=$run" "$v" >/dev/null
  volumes+=("$v")
  id=$(docker run --pull=never --rm -d --name "$run-$port" --label "astra.owner=$run" \
    --mount "type=volume,src=$v,dst=$data" --shm-size=256m \
    -p "127.0.0.1:$port:5432" -e POSTGRES_HOST_AUTH_METHOD=trust "$run")
  names+=("$id")
  [[ $(docker port "$id" 5432/tcp) == "127.0.0.1:$port" ]]
  bash scripts/ci/verify-test-postgres.sh "$id" "$pg"
  docker exec "$id" psql -XqAtU postgres -c 'SELECT system_identifier FROM pg_control_system()'
done
url=postgres://postgres@127.0.0.1
export SAGE_TEST_DATABASE_URL="$url:56051/postgres?sslmode=disable"
export SAGE_TEST_EXCLUSIVE_URL="$url:56052/postgres?sslmode=disable"
cd sidecar
status=0
run_program() {
  local package=$1 name=$2
  shift 2
  guard "$name"
  local raw=$RUNNER_TEMP/$name.jsonl
  go test -count=1 -cover -tags=integration -json -timeout=12m "$@" "$package" \
    >"$raw" 2>"$raw.err" || status=1
  grep -cE 'SKIP|TODO|PENDING' "$raw" "$raw.err" || [[ $? == 1 ]]
  grep -E '\.go:[0-9]+:' "$raw.err" | head -20 || true
  jq -r 'select(.Action=="build-output") | .Output
    |select(test("\\.go:[0-9]+:")) |select(test("://|password|token|credential|dsn=";"i")|not)
    | .[:240]' "$raw" | head -20 || true
  jq -c 'select(.Action=="fail" or .Action=="pass" or .Action=="skip" or
    ((.Output//"")|test("coverage:|SKIP|TODO|PENDING"))) |
    {Test,Action,Output}' "$raw" >"$out/$name.jsonl"
  jq -r 'select(.Action=="fail" or (.Output//""|test("coverage:"))) |
    ["PREFLIGHT_RESULT",.Package,.Action,.Test,.Output] | @tsv' "$raw" | head -70 || true
  jq -sc '[.[]|select(.Action=="fail")|.Test] as $failed |
    .[]|select(.Action=="output" and (.Test as $t|$failed|index($t))!=null)
    |select(.Output|test("://|password|token|credential|\\bdsn=";"i")|not)
    |{Test,Action,Output:(.Output[:4096])}' "$raw" >"$out/$name-fail.jsonl"
}
# Reproduce a shared CI server's closed template in a separate, disposable database.
docker exec "${names[0]}" psql -XqAtU postgres -v ON_ERROR_STOP=1 \
  -c 'CREATE DATABASE astra_idle_template WITH TEMPLATE template0 ALLOW_CONNECTIONS false'
require_test() {
  local name=$1 test=$2
  jq -es --arg t "$test" 'any(.[]; .Action=="pass" and .Test==$t)
    and all(.[]; .Action!="skip" and .Action!="fail")' "$out/$name.jsonl" >/dev/null || status=1
}
upgrade='^TestPG19(TruthLimitedBrief|ObjectsClusterAndDaily|ObjectsDatabaseAndEncoding)$'
run_program ./internal/upgradecheck upgradecheck -race -run "$upgrade"
require_test upgradecheck TestPG19TruthLimitedBrief
check='^Test(PG19DailyScopeRetirement|SubscriptionReset(Idle|AfterApplyError)'
if ((pg >= 15)); then
  check+='|SubscriptionRoute(ResetAfterSchedule|FreshCriticalAfterReset'
  check+='|FreshCountersPreserveReceipts)'
fi
run_program ./internal/analyzer analyzer -race -run "$check)$"
require_test analyzer TestPG19DailyScopeRetirement
require_test analyzer TestSubscriptionResetAfterApplyError
require_test analyzer TestSubscriptionResetIdle
jq -r 'select(.Action=="output" and (.Output|contains("subscription-reset PG"))) | .Output' \
  "$RUNNER_TEMP/analyzer.jsonl" | sed 's/.*subscription-reset/SUB_RESULT/' |
  grep -E '^SUB_RESULT PG1[4-9] ' || status=1
if ((pg >= 15)); then
  check='^Test(DeliveryJoinSourceWait|SignalDeliveryResetDuring(Postgres)?Claim)$'
  run_program ./internal/notify notify -race -run "$check"
  require_test notify TestSignalDeliveryResetDuringPostgresClaim
fi
if ((pg == 19)); then
  whole=TestReadSequences_EveryPassReadsTheWholeCatalogInSlices
  run_program ./internal/runway runway -race -run "^$whole$"
  require_test runway "$whole"
fi
run_program ./internal/autonomy autonomy -run '^TestPostgresFreezeHorizonsReadAggressiveAgesLive$'
require_test autonomy TestPostgresFreezeHorizonsReadAggressiveAgesLive
exit "$status"
