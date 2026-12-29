#!/usr/bin/env bash
# One disposable cluster on the hosted runner, with no registry writes.
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[0-9]+$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[0-9]+$ ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-compat-c1 ]]
unset SAGE_TEST_DATABASE_URL SAGE_TEST_EXCLUSIVE_URL SAGE_TEST_SECOND_CLUSTER_URL
unset PG_SAGE_CI_CONF
name="astra-compat-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT"
dir="$RUNNER_TEMP/$name"
mkdir "$dir"
label="astra.run=$name"
port=56041

cleanup() {
  local id owner
  if [[ -s "$dir/container" ]]; then
    id=$(<"$dir/container")
    [[ $id =~ ^[0-9a-f]{64}$ ]]
    owner=$(docker container inspect --format '{{ index .Config.Labels "astra.run" }}' "$id")
    [[ $owner == "$name" ]]
    docker container stop -t 20 "$id"
    docker container rm "$id"
  fi
  if [[ -s "$dir/image" ]]; then
    id=$(<"$dir/image")
    [[ $id =~ ^sha256:[0-9a-f]{64}$ ]]
    owner=$(docker image inspect --format '{{ index .Config.Labels "astra.run" }}' "$id")
    [[ $owner == "$name" ]]
    docker image rm --no-prune "$id"
  fi
  local remaining
  remaining=$(docker container ls -aq --filter "label=$label")
  [[ -z "$remaining" ]]
  remaining=$(docker image ls -q --filter "label=$label")
  [[ -z "$remaining" ]]
  echo "CHECK cleanup $name complete"
}

start_sample() {
  docker build --pull --load --progress=plain --label "$label" --iidfile "$dir/image" \
    -f scripts/ci/pg19/Dockerfile scripts/ci/images
  local image id binding volumes
  image=$(<"$dir/image")
  [[ $image =~ ^sha256:[0-9a-f]{64}$ ]]
  volumes=$(docker image inspect --format '{{json .Config.Volumes}}' "$image")
  jq -e 'keys == ["/var/lib/postgresql"]' <<<"$volumes"
  POSTGRES_PASSWORD=$(openssl rand -hex 24)
  export POSTGRES_PASSWORD
  docker create --cidfile "$dir/container" --pull=never --name "$name" \
    --label "$label" -p "127.0.0.1:$port:5432" -e POSTGRES_PASSWORD \
    --shm-size=256m --tmpfs /var/lib/postgresql:rw,size=768m "$image"
  id=$(<"$dir/container")
  [[ $id =~ ^[0-9a-f]{64}$ ]]
  docker start "$id"
  binding=$(docker port "$id" 5432/tcp)
  [[ "$binding" == "127.0.0.1:$port" ]]
  bash scripts/ci/verify-test-postgres.sh "$id" 19
  local sql stamp counters
  sql=$(<scripts/ci/pg19/vector.sql)
  local -a psql=(docker exec "$id" psql -qAtX -v ON_ERROR_STOP=1 -U postgres -d postgres)
  stamp=$("${psql[@]}" -c "$sql")
  [[ $stamp =~ ^1\.0\.0\|1\.0\.0\|off\|[0-9]+$ ]]
  echo "CHECK server $stamp"
  counters=$("${psql[@]}" -c "SELECT string_agg(attname, ',' ORDER BY attname)
    FROM pg_attribute WHERE attrelid='pg_stat_subscription_stats'::regclass
      AND attname IN ('sync_error_count','sync_table_error_count','sync_seq_error_count')")
  [[ "$counters" == sync_seq_error_count,sync_table_error_count ]]
  echo "CHECK pg_stat_subscription_stats $counters"
  SAGE_TEST_DATABASE_URL="postgres://postgres:$POSTGRES_PASSWORD@127.0.0.1:$port/postgres"
  export SAGE_TEST_DATABASE_URL="${SAGE_TEST_DATABASE_URL}?sslmode=disable"
  unset POSTGRES_PASSWORD
}

sample() {
  local select status=0
  cd sidecar
  select='^(TestPG19SubscriptionProjection|TestCollectSubscriptions_NoneIsEmptyNotNil'
  select+='|TestPG19CommunityWindowAndProviderLimits|TestPG19CommunityWarningWindow'
  select+='|TestPostgresEOLTable|TestSupport_ProvidersAndUnknowns'
  select+='|TestWindowEndTime_BadDateIsZero|TestNearEOL_Boundaries)$'
  go version
  go test -cover -count=1 -json -coverprofile="$dir/cover.out" -timeout 8m \
    -p 2 -parallel 2 -run "$select" ./internal/pgversion ./internal/collector \
    | sed -E 's#postgres(ql)?://[^@ ]+@#postgres://hidden@#g; s/[0-9a-f]{48}/hidden/g' \
    | tee "$dir/events.log" || status=$?
  if grep -nE '\b(SKIP|TODO|PENDING)\b|"Action":"skip"' "$dir/events.log"; then
    status=1
  fi
  if ! jq -se --arg filter "$select" \
    '[.[] | select(.Action=="pass" and .Test and (.Test | test($filter))) | .Test]
     | unique | length == 8' "$dir/events.log" >/dev/null; then
    echo "Did not see all eight expected pass events"
    status=1
  fi
  go tool cover -func="$dir/cover.out" | grep -E '(pgversion/|subscriptions\.go|total:)'
  return "$status"
}

trap cleanup EXIT
start_sample
sample
