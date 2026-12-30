#!/usr/bin/env bash
# Single use in the networkless hosted fixture. Never take a connection from the runner.
set -euo pipefail
umask 077
# shellcheck source=copy.sh
source /opt/drills/copy.sh
[[ $# == 3 && ( $3 == drill || $3 == api || $3 == cmd || $3 == path ) ]]
binary=/opt/drills/read.test
if [[ $3 == api ]]; then binary=/opt/drills/api.test; fi
if [[ $3 == cmd ]]; then binary=/opt/drills/schedule.test; fi
readonly binary
readonly primary=/var/lib/postgresql/primary primary_socket=/tmp/primary
readonly -a primary_ctl=(pg_ctl -D "$primary" -t 20 -w)
readonly utc_pattern='^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{6}Z$'

setup_failed() {
    printf 'DRILL_SETUP_FAIL %02d\n' "$phase" >&2
    if [[ $started == 1 && -e $primary/postmaster.pid ]]; then
        "${primary_ctl[@]}" -m fast stop >/dev/null
    fi
}

utc_now() {
    query primary postgres <<'SQL'
SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"');
SQL
}

seed_database() {
    local db=$1 key=$2 observed
    query primary "$db" -v changed="$key" -v marker="$marker" <<'SQL'
BEGIN;
CREATE SCHEMA app;
CREATE TABLE app.orders (
    id int PRIMARY KEY, amount int NOT NULL, created_at timestamptz NOT NULL
);
INSERT INTO app.orders
SELECT i, i * 10 + CASE WHEN i = :'changed'::int THEN 1 ELSE 0 END,
       timestamptz '2020-01-01 00:00:00+00'
FROM generate_series(1, 2003) i;
CREATE SCHEMA sage;
CREATE TABLE sage.snapshots (collected_at timestamptz NOT NULL);
INSERT INTO sage.snapshots VALUES (:'marker'::timestamptz);
COMMIT;
ANALYZE app.orders;
SQL
    observed=$(rows primary "$db" "$key")
    [[ $observed =~ ^2003\ [a-f0-9]{32}$ && $(read_marker primary "$db") == "$marker" ]]
    printf '%s\n' "$observed" >"$root/$db.rows"
}

start_primary() {
    mkdir "$primary_socket"
    initdb -D "$primary" -U postgres -E UTF8 --locale=C >/tmp/setup.log 2>&1
    started=1
    "${primary_ctl[@]}" -l /tmp/primary.log \
        -o "-h '' -k $primary_socket -p 56078 -c archive_mode=off" start >/dev/null
    query primary postgres >"$root/identity" <<'SQL'
SELECT current_setting('server_version_num'), system_identifier FROM pg_control_system();
SQL
    read -r version cluster <"$root/identity"
    [[ $version =~ ^${pg}[0-9]{4}$ && $cluster =~ ^[0-9]{18,20}$ ]]
    check_node primary postgres 56078
}

create_source() {
    query primary postgres <<'SQL'
CREATE DATABASE orders;
CREATE DATABASE nearcopy;
CREATE DATABASE farcopy;
SQL
    marker=$(utc_now)
    [[ $marker =~ $utc_pattern ]]
    printf '%s\n' "$marker" >"$root/marker"
    seed_database orders 0
    seed_database nearcopy 1000
    seed_database farcopy 1001
    cp -- "$root/orders.rows" "$root/source"
    [[ $(<"$root/nearcopy.rows") != "$(<"$root/source")" ]]
    [[ $(<"$root/farcopy.rows") != "$(<"$root/source")" ]]
    [[ $(<"$root/nearcopy.rows") != "$(<"$root/farcopy.rows")" ]]
    query primary orders -c "SELECT pg_relation_filepath('app.orders')" >"$root/relation"
    [[ $(<"$root/relation") =~ ^base/[0-9]+/[0-9]+$ ]]
}

take_backup() {
    local point latest
    pg_basebackup -h "$primary_socket" -p 56078 -U postgres -w -D "$backup" \
        -Fp -X stream -c fast >/tmp/backup.log 2>&1
    point=$(utc_now)
    [[ $point =~ $utc_pattern && $marker < $point ]]
    printf '%s\n' "$point" >"$root/point"
    query primary orders -c 'UPDATE sage.snapshots SET collected_at = clock_timestamp()'
    latest=$(read_marker primary orders)
    [[ $latest =~ $utc_pattern && $point < $latest ]]
    printf '%s\n' "$latest" >"$root/latest"
    pg_verifybackup "$backup" >/tmp/verify.log 2>&1
    check_source
}

start_peer() {
    local instance=$root/peer
    [[ ! -e /tmp/peer && ! -L /tmp/peer && ! -e $instance && ! -L $instance ]]
    mkdir /tmp/peer
    initdb -D "$instance" -U postgres -E UTF8 --locale=C >/tmp/second.log 2>&1
    pg_ctl -D "$instance" -t 20 -w -l /tmp/peer.log \
        -o "-h '' -k /tmp/peer -p 56080" start >/dev/null
    local meta
    meta=$(psql -XqAtw -h /tmp/peer -p 56080 -U postgres -d postgres -v ON_ERROR_STOP=1 \
        -c "SELECT current_setting('server_version_num'), system_identifier,
            current_setting('listen_addresses'),current_setting('data_directory'),
            current_setting('unix_socket_directories'),current_setting('port')
            FROM pg_control_system()")
    local other
    IFS='|' read -r _ other _ <<<"$meta"
    [[ $other =~ ^[0-9]{18,20}$ && $other != "$cluster" ]]
    [[ $meta == "$version|$other||$instance|/tmp/peer|56080" ]]
    echo "DRILL_PEER $version $other"
}

stop_peer() {
    pg_ctl -D "$root/peer" -t 20 -w -m fast stop >/dev/null
    [[ ! -e /tmp/peer/.s.PGSQL.56080 && ! -e $root/peer/postmaster.pid ]]
    rmdir -- /tmp/peer
    # The closed peer lives on a tmpfs removed with the container.
}

finish_primary() {
    local databases
    no_copy
    check_source
    databases=$(query primary postgres <<'SQL'
SELECT string_agg(datname::text, ',' ORDER BY datname)
FROM pg_database WHERE NOT datistemplate;
SQL
    )
    [[ $databases == farcopy,nearcopy,orders,postgres ]]
    "${primary_ctl[@]}" -m fast stop >/dev/null
    started=0
    [[ ! -e $primary_socket/.s.PGSQL.56078 && ! -e $primary/postmaster.pid ]]
    rmdir -- "$primary_socket"
    remove_tree "$primary"
    remove_tree "$backup"
}

phase=1 started=0
trap setup_failed EXIT
[[ $# == 3 && $1 =~ ^1[4-9]$ && $2 =~ ^[a-f0-9]{64}$ ]]
readonly pg=$1
[[ $HOME == "$root" && $(stat -f -c %T "$root" /tmp) == $'tmpfs\ntmpfs' ]]
if [[ $3 == path ]]; then
    [[ $(cd /opt/drills && sha256sum schedule.test api.test serve-path.sh |
        sha256sum | cut -d ' ' -f 1) == "$2" ]]
else
    [[ $(sha256sum "$binary") == "$2  $binary" ]]
fi
[[ ! -e $primary && ! -L $primary && ! -e $primary_socket && ! -L $primary_socket ]]
[[ ! -e $backup && ! -L $backup && ! -e /tmp/result.out ]]
no_copy
phase=2
start_primary
phase=3
create_source
phase=4
take_backup
read -r count digest <"$root/source"
[[ $count == 2003 && $digest =~ ^[a-f0-9]{32}$ ]]
printf 'DRILL_OPEN %s %s %s\n' "$version" "$cluster" "$digest"
if [[ $3 == path ]]; then
    # shellcheck source=serve-path.sh
    source /opt/drills/serve-path.sh
    exit 1
fi
phase=5
start_peer
rc=0
readonly source_url='postgres://postgres@/postgres?host=%2Ftmp%2Fprimary&port=56078'
readonly peer_url='postgres://postgres@/postgres?host=%2Ftmp%2Fpeer&port=56080'
readonly basic='PhysicalRestore$|RecoveryEvidence|WithinTolerance|RPO_|Passed_|ReceiptTTL_|Run_'
readonly states='Target_|Scheduler_|StartNow|Classify_|Summarize_|ResultJSON_|ValidHistory'
readonly storage='HistoryDB_|LastPassedResultDB_|StoreDB_|ReportDB_|UnknownReasonDB_'
readonly live='RunDB_(Happy|NoTables|Operator|Closed|CreateError|Destroy|RestoreCommandDrill)'
selection="^Test($basic|$states|$storage|$live)"
if [[ $3 == api ]]; then
    selection='^TestRestore(Evidence|DrillRoutesDB_(LimitCaps|ConcurrentRequests|EachStatus))'
elif [[ $3 == cmd ]]; then
    selection='^TestRestore(EvidenceRegistration|DrillResults_)'
fi
SAGE_TEST_DATABASE_URL="$source_url&sslmode=disable" \
    SAGE_TEST_SECOND_CLUSTER_URL="$peer_url&sslmode=disable" \
    "$binary" -test.run="$selection" -test.count=1 -test.v=test2json \
    -test.parallel=1 -test.timeout=190s -test.coverprofile=/tmp/result.out || rc=$?
[[ -s /tmp/result.out ]]
phase=6
stop_peer
finish_primary
trap - EXIT
printf 'DRILL_STOP %s %s %s\n' "$version" "$cluster" "$digest"
exit "$rc"
