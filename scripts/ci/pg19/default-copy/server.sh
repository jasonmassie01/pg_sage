#!/usr/bin/env bash
# Fixed settings on disposable clusters. No host paths or connection arguments.
set -euo pipefail
shopt -s inherit_errexit
umask 077
[[ $# == 1 && $1 =~ ^[0-9a-f]{64}$ && $0 == /opt/default-copy/server.sh ]]
[[ $HOME == /var/lib/postgresql && $PWD == "$HOME" && -f /.dockerenv ]]
[[ $(stat -f -c %T "$HOME" /tmp) == $'tmpfs\ntmpfs' ]]
[[ $(sha256sum "$0") == "$1  $0" ]]
readonly root=$HOME/default-copy sock=/tmp/default-copy bin=/usr/lib/postgresql
readonly -A ports=([18]=56078 [19]=56079)
declare -A ids=() versions=() sqlstates=()
phase=initialize
first=none
active=0
prepared=0
inventory=blank
baseline=
observed=

emit() {
    printf 'DC phase=%s event=%s\n' "$phase" "$*"
}

failure() {
    if [[ $first == none ]]; then
        first=$phase.$1
    fi
    emit "failure kind=$1 first=$first"
}

control() {
    local pg=$1 data=$root/$1 raw sid state
    [[ $(<"$data/PG_VERSION") == "$pg" && ! -e $data/postmaster.pid ]]
    [[ ! -e $sock/.s.PGSQL.${ports[$pg]} ]]
    raw=$("$bin/$pg/bin/pg_controldata" "$data" 2>>/tmp/ctl.log)
    sid=$(awk -F ': *' '$1=="Database system identifier"{print $2}' <<<"$raw")
    state=$(awk -F ': *' '$1=="Database cluster state"{print $2}' <<<"$raw")
    [[ $sid =~ ^[0-9]{18,20}$ && $state == 'shut down' ]]
    if [[ $phase == initialize ]]; then
        ids[$pg]=$sid
    fi
    [[ $sid == "${ids[$pg]}" ]]
    emit "stopped pg=$pg id=$sid"
}

pair() {
    control 18
    control 19
    [[ ${ids[18]} != "${ids[19]}" ]]
}

initialize() {
    local pg
    [[ ! -e $root && ! -e $sock ]]
    mkdir "$root" "$sock"
    for pg in 18 19; do
        "$bin/$pg/bin/initdb" -D "$root/$pg" -E UTF8 --locale=C -k >/tmp/init-$pg.log 2>&1
    done
    pair
}

query() {
    local pg=$1 db=$2
    shift 2
    "$bin/$pg/bin/psql" -XqAtw -h "$sock" -p "${ports[$pg]}" -U postgres -d "$db" \
        -v ON_ERROR_STOP=1 "$@" 2>>/tmp/query.log
}

online() {
    local pg=$1 db=$2 roster=postgres,template0,template1 row version expected
    [[ $active == "$pg" && -S $sock/.s.PGSQL.${ports[$pg]} ]]
    if [[ $inventory == seeded ]]; then
        roster=astra_copy,$roster
    fi
    row=$(query "$pg" "$db" <<'SQL'
SELECT current_setting('server_version_num'),current_setting('listen_addresses'),
       current_setting('port'),current_setting('unix_socket_directories'),
       current_setting('data_directory'),(SELECT system_identifier FROM pg_control_system()),
       current_setting('data_checksums'),current_database(),inet_server_addr() IS NULL,
       (SELECT string_agg(datname,',' ORDER BY datname) FROM pg_database);
SQL
)
    version=${row%%|*}
    [[ $version =~ ^${pg}[0-9]{4}$ ]]
    expected="$version||${ports[$pg]}|$sock|$root/$pg|${ids[$pg]}|on|$db|t|$roster"
    [[ $row == "$expected" ]]
    if [[ -z ${versions[$pg]:-} ]]; then
        versions[$pg]=$version
    fi
    [[ $version == "${versions[$pg]}" ]]
}

start() {
    local pg=$1
    [[ $active == 0 ]]
    control "$pg"
    inventory=$2
    "$bin/$pg/bin/pg_ctl" -D "$root/$pg" -w -t 20 -l "/tmp/pg-$pg.log" \
        -o "-h '' -k $sock -p ${ports[$pg]}" start >>/tmp/ctl.log 2>&1
    active=$pg
    online "$pg" postgres
    emit "open pg=$pg version=${versions[$pg]} id=${ids[$pg]} inventory=$inventory"
    if [[ $inventory == blank ]]; then
        [[ $(query "$pg" postgres -c 'SELECT count(*) FROM pg_db_role_setting') == 0 ]]
    fi
}

stop() {
    local pg=$active
    online "$pg" postgres
    "$bin/$pg/bin/pg_ctl" -D "$root/$pg" -w -t 20 -m fast stop >>/tmp/ctl.log 2>&1
    active=0
    control "$pg"
}

attempt() {
    local key=$1 statement=$2 code
    online 18 astra_copy
    code=$(printf '%s\n' '\set ON_ERROR_STOP off' "$statement" '\echo :SQLSTATE' |
        query 18 astra_copy)
    [[ $code =~ ^[0-9A-Z]{5}$ ]]
    sqlstates[$key]=$code
    emit "statement key=$key sqlstate=$code"
    if [[ $code != 00000 ]]; then
        failure "$key"
    fi
    online 18 astra_copy
}

read_settings() {
    query "$1" astra_copy <<'SQL'
WITH globals AS (
    SELECT setconfig FROM pg_db_role_setting WHERE setdatabase=0 AND setrole=0
), db AS (
    SELECT setconfig FROM pg_db_role_setting
    WHERE setrole=0 AND setdatabase=(SELECT oid FROM pg_database WHERE datname=current_database())
), live AS (
    SELECT name,setting||'.'||COALESCE(unit,'none')||'.'||replace(source,' ','_') AS value
    FROM pg_settings
)
SELECT (SELECT count(*) FROM pg_db_role_setting),
       (SELECT count(*) FROM globals),
       COALESCE((SELECT cardinality(setconfig) FROM globals),0),
       (SELECT count(*) FROM globals WHERE 'escape_string_warning=on'=ANY(setconfig)),
       (SELECT count(*) FROM globals WHERE 'work_mem=7777kB'=ANY(setconfig)),
       (SELECT count(*) FROM db WHERE setconfig=ARRAY['maintenance_work_mem=67891kB']),
       COALESCE((SELECT value FROM live WHERE name='escape_string_warning'),'absent'),
       COALESCE((SELECT value FROM live WHERE name='work_mem'),'absent'),
       COALESCE((SELECT value FROM live WHERE name='maintenance_work_mem'),'absent');
SQL
}

snapshot() {
    local pg=$1 total rows items esc mem ctrl es ws ms
    online "$pg" astra_copy
    observed=$(read_settings "$pg")
    [[ $observed =~ ^([0-9]+\|){6}([A-Za-z0-9_.-]+\|){2}[A-Za-z0-9_.-]+$ ]]
    IFS='|' read -r total rows items esc mem ctrl es ws ms <<<"$observed"
    emit "catalog pg=$pg total=$total both_zero=$rows items=$items escape_on=$esc" \
        "work_7777=$mem db_67891=$ctrl"
    emit "effective pg=$pg escape_string_warning=$es work_mem=$ws maintenance_work_mem=$ms"
    [[ $ctrl == 1 && $ms == 67891.kB.database ]]
    [[ $ws =~ ^[0-9]+\.kB\.[A-Za-z_]+$ ]]
    [[ $es == absent || $es =~ ^(on|off)\.none\.[A-Za-z_]+$ ]]
    (( total == rows + 1 && items == esc + mem && rows == (items > 0) ))
    online "$pg" astra_copy
}

seed() {
    phase=source
    start 18 blank
    query 18 postgres -c 'CREATE DATABASE astra_copy'
    inventory=seeded
    online 18 astra_copy
    query 18 astra_copy -c "ALTER DATABASE astra_copy SET maintenance_work_mem TO '67891kB'"
    phase=control
    snapshot 18
    [[ $observed == '1|0|0|0|0|1|'* ]]
    phase=configure
    attempt escape_string_warning 'ALTER ROLE ALL SET escape_string_warning TO on;'
    attempt work_mem "ALTER ROLE ALL SET work_mem TO '7777kB';"
    phase=baseline
    snapshot 18
    baseline=$observed
    prepared=1
    if [[ ${sqlstates[escape_string_warning]} == 00000 && ${sqlstates[work_mem]} == 00000 ]]; then
        if [[ $baseline != '2|1|2|1|1|1|on.none.global|7777.kB.global|67891.kB.database' ]]; then
            failure unexpected_source
        fi
    fi
    stop
}

diagnose() {
    local dir=$root/19/pg_upgrade_output.d marker=$1 hits errors restore signal=none
    local -a logs=(native.log)
    local file
    if [[ -d $dir ]]; then
        find "$dir" -type f -name '*.log' -newer begin -print0 >files
        while IFS= read -r -d '' file; do
            logs+=("$file")
        done <files
    fi
    hits=$(awk -v key="$marker" 'index($0,key){n++} END{print n+0}' native.log)
    errors=$(awk '/ERROR:[[:space:]]+unrecognized configuration parameter "escape_string_warning"/ {
        n++
    } END{print n+0}' "${logs[@]}")
    restore=$(awk '/Restoring global objects in the new cluster/{n++} END{print n+0}' native.log)
    if (( errors > 0 )); then
        signal=escape_error
    elif (( native_failed || hits != 1 )); then
        signal=undetermined
    fi
    emit "evidence marker_lines=$hits escape_error_lines=$errors files=${#logs[@]}" \
        "global_restore_lines=$restore signal=$signal"
    if (( hits != 1 || errors != 0 )); then
        failure evidence
        native_failed=1
    fi
}

native() {
    local step=$1 limit=45 rc=0 marker='Upgrade Complete' native_failed=0
    local -a args=(--copy --retain -b "$bin/18/bin" -B "$bin/19/bin" -d "$root/18"
        -D "$root/19" --socketdir="$sock" -p 56078 -P 56079 -j 1)
    phase=blank_before_$step
    start 19 blank
    stop
    phase=$step
    pair
    if [[ $step == check ]]; then
        args+=(--check)
        marker='Clusters are compatible'
        limit=30
    fi
    mkdir "$root/$step"
    cd "$root/$step"
    touch begin
    timeout -k 3 "$limit" "$bin/19/bin/pg_upgrade" "${args[@]}" >native.log 2>&1 || rc=$?
    emit "native rc=$rc"
    if (( rc != 0 )); then
        failure native
        native_failed=1
    fi
    diagnose "$marker"
    cd "$root"
    pair
    (( native_failed == 0 ))
}

transfer() {
    local initial
    native check
    phase=between
    start 18 seeded
    snapshot 18
    [[ $observed == "$baseline" ]]
    emit 'matched pg=18'
    stop
    native copy
    phase=first
    start 19 seeded
    snapshot 19
    initial=$observed
    stop
    phase=restart
    start 19 seeded
    snapshot 19
    [[ $observed == "$initial" ]]
    emit 'matched pg=19'
    stop
}

recover() {
    if (( active != 0 )); then
        stop
    fi
    pair
    start 18 seeded
    snapshot 18
    [[ $observed == "$baseline" ]]
    emit 'matched pg=18'
    stop
    pair
}

finish() {
    local rc=$? fallback=unavailable status
    trap - EXIT
    trap '' INT TERM HUP
    if (( rc != 0 )); then
        failure "exit_$rc"
    fi
    phase=fallback
    if (( prepared )); then
        set +e
        (set -e; recover)
        status=$?
        set -e
        if (( status == 0 )); then
            fallback=ok
        else
            fallback=unverified
            failure "recovery_$status"
        fi
    else
        failure source_unprepared
    fi
    if [[ $first != none && $rc == 0 ]]; then
        rc=1
    fi
    phase=finish
    emit "result first=$first fallback=$fallback rc=$rc"
    exit "$rc"
}

trap finish EXIT
trap 'exit 130' INT TERM HUP
initialize
seed
transfer
