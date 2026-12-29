#!/usr/bin/env bash
# A disposable pair per hosted runner, with no registry writes.
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[0-9]+$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[0-9]+$ ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-upgrade-c1 ]]
unset SAGE_TEST_DATABASE_URL SAGE_TEST_EXCLUSIVE_URL SAGE_TEST_SECOND_CLUSTER_URL
unset PG_SAGE_CI_CONF ASTRA_UPGRADE_PEER
unset PGHOST PGPORT PGUSER PGDATABASE PGDATA PGOPTIONS PGSERVICE PGSERVICEFILE
major=${PG_MAJOR:?choose a server major}
[[ $major =~ ^1[4-9]$ ]]
name="astra-upgrade-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-pg$major"
dir="$RUNNER_TEMP/$name"
mkdir "$dir"
label="astra.run=$name"
port=56041
peer=19
if (( major == 19 )); then peer=18; fi
peer_name="astra-pair-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-pg$peer"
peer_dir="$dir/peer"
mkdir "$peer_dir"

cleanup() {
  local id owner
  if [[ -s "$dir/container" ]]; then
    id=$(<"$dir/container")
    [[ $id =~ ^[0-9a-f]{64}$ ]]
    owner=$(docker container inspect --format '{{ index .Config.Labels "astra.run" }}' "$id")
    [[ $owner == "$name" ]]
    if ! docker container stop -t 20 "$id"; then
      echo "Normal stop failed for this job's disposable cluster, removing by verified ID" >&2
      docker container rm --force "$id"
    else
      docker container rm "$id"
    fi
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

prepare_image() {
  local ref volumes
  data=/var/lib/postgresql
  if (( major == 19 )); then
    docker build --pull --load --progress=plain --label "$label" --iidfile "$dir/image" \
      -f scripts/ci/pg19/Dockerfile scripts/ci/images
    image=$(<"$dir/image")
  else
    if (( major < 18 )); then data+=/data; fi
    ref="ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg${major}-r2"
    docker pull "$ref"
    image=$(docker image inspect --format '{{.Id}}' "$ref")
    docker image inspect --format 'CHECK mirror {{json .RepoDigests}}' "$ref"
  fi
  [[ $image =~ ^sha256:[0-9a-f]{64}$ ]]
  volumes=$(docker image inspect --format '{{json .Config.Volumes}}' "$image")
  jq -e --arg path "$data" 'keys == [$path]' <<<"$volumes"
  echo "CHECK image $image"
}

inspect_server() {
  local stamp counters workers
  local -a psql=(docker exec -i "$1" psql -qAtX -v ON_ERROR_STOP=1 -U postgres -d postgres)
  bash scripts/ci/verify-test-postgres.sh "$1" "$major"
  # PG14 psql -c only prints the last result, which here is ROLLBACK.
  stamp=$("${psql[@]}" -f - < scripts/ci/pg19/vector.sql)
  echo "CHECK server $stamp"
  if (( major == 19 )); then
    [[ $stamp =~ ^1\.0\.0\|1\.0\.0\|off\|[0-9]+$ ]]
  else
    [[ $stamp =~ ^0\.8\.2\|0\.8\.2\|off\|[0-9]+$ ]]
  fi
  verify_endpoint "$1" "${stamp##*|}"
  member_id=${stamp##*|}
  echo "CHECK member $name port=$port id=$member_id major=$major"
  stage_packages "$1"
  if (( major < 19 )); then inspect_routine_dump "$1"; fi
  if (( major == 14 )); then
    counters=$("${psql[@]}" -c \
      "SELECT to_regclass('pg_catalog.pg_stat_subscription_stats') IS NULL")
    [[ $counters == t ]]
    counters=absent
  else
    counters=$("${psql[@]}" -c "SELECT string_agg(attname, ',' ORDER BY attname)
      FROM pg_attribute WHERE attrelid='pg_stat_subscription_stats'::regclass
        AND attname IN ('sync_error_count','sync_table_error_count','sync_seq_error_count')")
    if (( major == 19 )); then
      [[ "$counters" == sync_seq_error_count,sync_table_error_count ]]
    else
      [[ "$counters" == sync_error_count ]]
    fi
  fi
  echo "CHECK pg_stat_subscription_stats $counters"
  workers=$("${psql[@]}" -c "SELECT coalesce(string_agg(name, ',' ORDER BY name), 'absent')
    FROM pg_settings WHERE name IN ('io_workers', 'io_min_workers', 'io_max_workers')")
  echo "CHECK worker names $workers"
  case "$major" in
    19) [[ $workers == io_max_workers,io_min_workers ]] ;;
    18) [[ $workers == io_workers ]] ;;
    *) [[ $workers == absent ]] ;;
  esac
}

# Only the host-created disposable container receives SQL-only test packages.
# Refuse a name collision and check transferred bytes before running tests.
stage_packages() {
  local id=$1 root="/usr/share/postgresql/$major/extension" owner
  local -a names=(astra_{link,island,abort}{.control,--1.0.sql,--2.0.sql})
  names+=(astra_{link,abort}--1.0--2.0.sql)
  [[ $id =~ ^[a-f0-9]{64}$ && $id == "$(<"$dir/container")" ]]
  owner=$(docker container inspect --format '{{index .Config.Labels "astra.run"}}' "$id")
  [[ $owner == "$name" ]]
  [[ $(docker exec "$id" readlink -e "$root") == "$root" ]]
  local sql="SELECT setting FROM pg_catalog.pg_config WHERE name = 'SHAREDIR'"
  local -a query=(docker exec "$id" psql -qAtX -v ON_ERROR_STOP=1 -U postgres -d postgres)
  [[ $("${query[@]}" -c "$sql") == "/usr/share/postgresql/$major" ]]
  install_files "$id" "$root" scripts/ci/pg19/fixtures "${names[@]}"
  echo "CHECK fixtures PG$major files=11"
  local side=source
  names=(astra_{down,patch,nodefault}.control)
  if (( major == 19 )); then
    side=target
    names+=(astra_down--1.0.sql astra_down--2.0--1.0.sql)
    names+=(astra_patch--1.0--2.0.sql astra_nodefault--2.0.sql)
  else
    names+=(astra_down--2.0.sql astra_patch--1.0.sql astra_nodefault--1.0.sql)
  fi
  install_files "$id" "$root" "scripts/ci/pg19/variants/$side" "${names[@]}"
  echo "CHECK variant PG$major $side files=${#names[@]}"
  install_files "$id" "$root" scripts/ci/pg19/matching astra_folio{.control,--1.0.sql}
  echo "CHECK matching PG$major files=2"
}

install_files() {
  local id=$1 root=$2 fixture_dir=$3 file i observed
  shift 3
  [[ $(find "$fixture_dir" -mindepth 1 | wc -l) -eq $# ]]
  for file in "$@"; do
    [[ -f "$fixture_dir/$file" && ! -L "$fixture_dir/$file" ]]
    docker exec "$id" test ! -e "$root/$file"
  done
  docker cp "$fixture_dir/." "$id:$root/"
  for file in "$@"; do
    read -r i _ < <(sha256sum "$fixture_dir/$file")
    observed=$(docker exec "$id" sha256sum "$root/$file")
    [[ $i =~ ^[a-f0-9]{64}$ && ${observed%% *} == "$i" ]]
  done
}

verify_endpoint() {
  local active root type entry host
  local -a direct=(docker exec "$1" psql -qAtX -v ON_ERROR_STOP=1 -U postgres -d postgres)
  active=$("${direct[@]}" -c 'SHOW data_directory')
  [[ $active == "$data" || $active == "$data/"* ]]
  root=$(docker container inspect --format '{{json .HostConfig.Tmpfs}}' "$1")
  jq -e --arg path "$data" 'keys == [$path] and .[$path] == "rw,size=768m"' <<<"$root"
  type=$(docker exec "$1" stat -f -c %T "$active")
  [[ "$type" == tmpfs ]]
  echo "CHECK data $active $type"
  entry="SELECT system_identifier, current_setting('server_version_num')::int / 10000
      FROM pg_control_system()"
  host=$(PGPASSWORD="$POSTGRES_PASSWORD" PGCONNECT_TIMEOUT=8 \
    psql -qAtX -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$port" -U postgres -d postgres -c "$entry")
  [[ "$host" == "$2|$major" ]]
  echo "CHECK loopback $host"
}

start_sample() {
  local id binding mounts
  prepare_image
  POSTGRES_PASSWORD=$(openssl rand -hex 24)
  export POSTGRES_PASSWORD
  docker create --cidfile "$dir/container" --pull=never --name "$name" \
    --label "$label" -p "127.0.0.1:$port:5432" -e POSTGRES_PASSWORD \
    --shm-size=256m --tmpfs "$data:rw,size=768m" "$image"
  id=$(<"$dir/container")
  [[ $id =~ ^[0-9a-f]{64}$ ]]
  mounts=$(docker container inspect --format '{{json .Mounts}}' "$id")
  jq -e 'all(.[]; .Type == "tmpfs")' <<<"$mounts"
  docker start "$id"
  binding=$(docker port "$id" 5432/tcp)
  [[ "$binding" == "127.0.0.1:$port" ]]
  inspect_server "$id"
  SAGE_TEST_DATABASE_URL="postgres://postgres:$POSTGRES_PASSWORD@127.0.0.1:$port/postgres"
  export SAGE_TEST_DATABASE_URL="${SAGE_TEST_DATABASE_URL}?sslmode=disable"
  unset POSTGRES_PASSWORD
}

inspect_routine_dump() {
  local result permanent temp
  local -a psql=(docker exec -i "$1" psql -XqAt -v ON_ERROR_STOP=1 -U postgres -d postgres)
  result=$("${psql[@]}" -f - <<'SQL'
CREATE DATABASE astra_scope;
\connect astra_scope
CREATE TEMP TABLE session_state(i integer);
CREATE FUNCTION pg_temp.only_in_session() RETURNS int LANGUAGE sql
    SET escape_string_warning = on AS 'SELECT 1';
CREATE FUNCTION public.survives_session() RETURNS int LANGUAGE sql
    SET escape_string_warning = on AS 'SELECT 2';
SELECT count(*), count(*) FILTER (WHERE pronamespace = pg_my_temp_schema())
  FROM pg_proc WHERE proname IN ('only_in_session', 'survives_session') AND proconfig IS NOT NULL;
\! pg_dump -U postgres -s -f /tmp/astra_scope.sql astra_scope && echo dump-ok
SELECT count(*) FROM pg_proc WHERE pronamespace = pg_my_temp_schema()
  AND proname = 'only_in_session';
\connect postgres
DROP DATABASE astra_scope;
SQL
  )
  [[ $(LC_ALL=C sort <<<"$result") == $'1\n2|1\ndump-ok' ]]
  permanent=$(docker exec "$1" grep -c '^CREATE FUNCTION public.survives_session(' \
      /tmp/astra_scope.sql)
  temp=$(docker exec "$1" awk '/only_in_session/{n++} END {print n+0}' /tmp/astra_scope.sql)
  [[ $permanent == 1 && $temp == 0 ]]
  echo "CHECK routine dump visible=2 session=1 permanent=$permanent transient=$temp"
}

select_cases() {
  local all=scripts/ci/pg19/targets.names
  [[ $(wc -l < "$all") -eq 131 ]]
  LC_ALL=C sort -cu "$all"
  if grep -nEv '^(all|before18|icu) Test[A-Za-z0-9_]+$' "$all"; then return 1; fi
  awk -v pg="$major" '
    $1=="all" || ($1=="before18" && pg<18) ||
       ($1=="icu" && pg>=15 && pg<18) {
      print $2
      next
    }
    { print "CHECK excluded by version " $0 > "/dev/stderr" }
  ' "$all" | LC_ALL=C sort > "$dir/names"
  LC_ALL=C sort -cu "$dir/names"
  local expected=121
  if (( major < 18 )); then expected=131; fi
  if (( major == 14 )); then expected=130; fi
  [[ $(wc -l < "$dir/names") -eq $expected ]]
  {
    cat "$dir/names"
    printf '%s\n' TestPG19MixedReportFindings/{warn,block}
  } | LC_ALL=C sort > "$dir/started"
  LC_ALL=C sort -cu "$dir/started"
  echo "CHECK selected $expected upgrade and calendar cases plus two named children"
}

sample() {
  local filter status=0
  select_cases
  cd sidecar
  filter="^($(paste -sd '|' "$dir/names"))$"
  go version
  go test -cover -count=1 -json -coverprofile="$dir/cover.out" -timeout 8m \
    -p 2 -parallel 2 -run "$filter" ./internal/pgversion ./internal/upgradecheck \
    | sed -E 's#postgres(ql)?://[^@ ]+@#postgres://hidden@#g; s/[0-9a-f]{48}/hidden/g' \
    | tee "$dir/events.log" || status=$?
  if grep -nE '\b(SKIP|TODO|PENDING)\b|"Action":"skip"' "$dir/events.log"; then
    status=1
  fi
  local event
  for event in run pass; do
    jq -r --arg event "$event" 'select(.Action==$event and .Test) | .Test' \
      "$dir/events.log" | LC_ALL=C sort > "$dir/actual"
    if ! diff -u "$dir/started" "$dir/actual"; then status=1; fi
  done
  if ! jq -se 'all(.[]; .Action != "fail" and .Action != "skip") and
      ([.[] | select(.Action == "pass" and (.Test|not)) | .Package] | sort ==
      ["github.com/pg-sage/sidecar/internal/pgversion",
       "github.com/pg-sage/sidecar/internal/upgradecheck"])' \
      "$dir/events.log" >/dev/null; then status=1; fi
  go tool cover -func="$dir/cover.out"
  return "$status"
}

start_peer() {
  local major="$peer" name="$peer_name" label="astra.run=$peer_name" port=56042
  local dir="$peer_dir" image data SAGE_TEST_DATABASE_URL
  start_sample
  export ASTRA_UPGRADE_PEER="$SAGE_TEST_DATABASE_URL"
}

retire_peer() {
  local dir="$peer_dir" name="$peer_name" label="astra.run=$peer_name"
  cleanup
}

retire_pair() {
  local rc=$?
  trap - EXIT
  set +e
  (set -e; cleanup)
  if (( $? != 0 )); then rc=1; fi
  (set -e; retire_peer)
  if (( $? != 0 )); then rc=1; fi
  exit "$rc"
}

trap retire_pair EXIT
start_sample
primary_id=$member_id
start_peer
[[ $primary_id != "$member_id" ]]
for fixture in pair inventory paired_store paths judge variants receiver gaps fresh matching \
  catalog_reuse \
  settings_visibility \
  peer_schema \
  schema_recheck \
  publication \
  publication_judge \
  generated_publication \
  publication_bounds \
  publication_overlap \
  publication_partition \
  publication_listgen; do
  test_file="sidecar/internal/upgradecheck/pg19_${fixture}_db_test.go"
  [[ ! -e $test_file ]]
  cp "scripts/ci/pg19/$fixture.go.txt" "$test_file"
done
sample
