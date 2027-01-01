#!/usr/bin/env bash
# Only the hosted networkless fixture may enter this script. No ambient connection settings.
set -eEuo pipefail
shopt -s inherit_errexit
umask 077
source /opt/drills/copy.sh
readonly primary=$root/primary psock=/tmp/primary binary=/opt/drills/read.test
readonly -a ctl=(pg_ctl -D "$primary" -t 20 -w)
readonly stamp='^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{6}Z$'
[[ $(stat -f -c %T "$root" /tmp) == $'tmpfs\ntmpfs' ]]
[[ $(pwd -P) == "$root" || $(pwd -P) == /tmp/TestG8Judge* ]]
phase=1
trap 'printf "G8_SHELL_FAILURE %d\n" "$phase" >&2' ERR

clock_now() {
    query primary postgres <<'SQL'
SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"');
SQL
}

start_node() {
    no_copy
    [[ ! -e $primary && ! -e $psock && ! -e $backup && ! -e /tmp/g8.cover ]]
    mkdir "$psock"
    initdb -D "$primary" -U postgres -E UTF8 --locale=C >/tmp/g8-init 2>&1
    "${ctl[@]}" -l /tmp/g8-primary -o "-h '' -k $psock -p 56078 -c archive_mode=off" \
        start >/dev/null
    query primary postgres >"$root/identity" <<'SQL'
SELECT current_setting('server_version_num'), system_identifier FROM pg_control_system();
SQL
    check_node primary postgres 56078
}

init_schema() {
    local db
    query primary postgres <<'SQL'
CREATE DATABASE orders;
CREATE DATABASE sibling;
CREATE DATABASE control;
SQL
    for db in orders sibling; do
        query primary "$db" <<'SQL'
CREATE SCHEMA app;
CREATE TABLE app.orders(id int PRIMARY KEY, amount int NOT NULL, created_at timestamptz NOT NULL);
CREATE SCHEMA sage;
CREATE TABLE sage.snapshots (collected_at timestamptz NOT NULL);
SQL
    done
}

host() {
    local pg=$1 version cluster plan rc=0 cases=/opt/drills/g8-cases/$1
    [[ $2 =~ ^[a-f0-9]{64}$ && $3 == judge && $HOME == "$root" && $(pwd -P) == "$root" ]]
    [[ $(sha256sum "$binary") == "$2  $binary" && -f $cases && ! -L $cases ]]
    phase=2
    start_node
    read -r version cluster <"$root/identity"
    [[ $version =~ ^$pg[0-9]{4}$ && $cluster =~ ^[0-9]{18,20}$ ]]
    init_schema
    if [[ $pg == 19 ]]; then
        query primary orders >/dev/null <<'SQL'
CREATE TABLE app.shipment_history AS
SELECT i AS event_no, repeat(md5(i::text), 31) AS details
FROM generate_series(1, 262144) g(i);
ANALYZE app.shipment_history;
SQL
        query primary orders >"$root/shipments" <<'SQL'
SELECT pg_relation_filepath('app.shipment_history'::regclass)
FROM app.shipment_history
HAVING count(*) = 262144 AND sum(event_no) = 34359869440
    AND sum(octet_length(details)) = 260046848;
SQL
        [[ $(<"$root/shipments") =~ ^base/[0-9]+/[0-9]+$ ]]
    fi
    plan=$(sha256sum "$cases" | cut -d' ' -f1)
    printf 'G8_OPEN %s %s %s %s\n' "$version" "$cluster" "$2" "$plan"
    phase=3
    "$binary" -test.run='^TestG8Judge$' -test.count=1 -test.v=test2json \
        -test.parallel=1 -test.timeout=205s -test.coverprofile=/tmp/g8.cover || rc=$?
    [[ -s /tmp/g8.cover ]]
    if [[ $pg == 19 ]]; then
        [[ -s $root/sizes && $(wc -l <"$root/sizes") -eq 15 ]]
        cat "$root/sizes"
    fi
    phase=4
    no_copy
    check_node primary orders 56078
    if [[ -e $backup ]]; then remove_tree "$backup"; fi
    "${ctl[@]}" -m fast stop >/dev/null
    [[ ! -e $primary/postmaster.pid && ! -e $psock/.s.PGSQL.56078 ]]
    rmdir "$psock"
    remove_tree "$primary"
    printf 'G8_STOP %s %s %s\n' "$version" "$cluster" "$rc"
    exit "$rc"
}

seed_orders() {
    query primary "$1" -v n="$2" -v salt="$3" -v key="$4" -v marker="$5" <<'SQL'
BEGIN;
TRUNCATE app.orders, sage.snapshots;
INSERT INTO app.orders
SELECT i, i*7 + :'salt'::int + (i = :'key'::int)::int,
       timestamptz '2023-01-01 00:00:00+00' + i * interval '1 second'
FROM generate_series(1, :'n'::int) i;
INSERT INTO sage.snapshots VALUES (:'marker'::timestamptz);
COMMIT;
ANALYZE app.orders;
SQL
    [[ $(read_marker primary "$1") == "$5" ]]
}

prepare() {
    local arg marker point latest manifest bytes relname i
    local mode=$1
    shift
    for arg in "$@"; do [[ $arg =~ ^[0-9]{1,9}$ ]]; done
    [[ $1 -ge 6000 && $1 -le 50000 && $3 -le $1 && $5 -le 3 && $6 -lt 8 ]]
    no_copy
    check_node primary orders 56078
    if [[ -e $backup ]]; then remove_tree "$backup"; fi
    marker=$(query primary postgres -v skew="$4" <<'SQL'
SELECT to_char((clock_timestamp() - :'skew'::integer * interval '1 second')
               AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"');
SQL
    )
    [[ $marker =~ $stamp ]]
    seed_orders orders "$1" "$2" 0 "$marker"
    seed_orders sibling "$1" "$2" "$3" "$marker"
    relname=app.orders
    if [[ $8 == 1 ]]; then relname=app.orders_pkey; fi
    query primary orders -v rel="$relname" >"$root/target" <<'SQL'
SELECT pg_relation_filepath(:'rel'::regclass);
SQL
    printf '%s %s\n' "$6" "$7" >"$root/offset"
    for ((i=0; i<$5; i++)); do
        query primary orders -c 'SELECT pg_switch_wal()' >/dev/null
    done
    phase=6
    pg_basebackup -h "$psock" -p 56078 -U postgres -w -D "$backup" \
        -Fp -X stream -c fast >/tmp/g8-backup 2>&1
    point=$(clock_now)
    [[ $point =~ $stamp && $marker < $point ]]
    pg_verifybackup "$backup" >/tmp/g8-verify 2>&1
    manifest=$(sha256sum "$backup/backup_manifest" | cut -d' ' -f1)
    printf '%s\n' "$manifest" >"$root/manifest"
    bytes=$(du -sb "$backup" | cut -f1)
    local actual_version cluster_id
    read -r actual_version cluster_id <"$root/identity"
    [[ $actual_version =~ ^1[4-9][0-9]{4}$ ]]
    if [[ $actual_version =~ ^19 ]]; then
        local rel heap
        [[ -s $root/shipments ]]
        rel=$(<"$root/shipments")
        [[ $rel =~ ^base/[0-9]+/[0-9]+$ ]]
        heap=$(stat -c %s "$backup/$rel")
        [[ $heap -ge 262144000 && $bytes -gt 314572800 ]]
        printf 'G8_SCALE %s %s %s\n' "$manifest" "$heap" "$bytes" >>"$root/sizes"
    fi
    if [[ $mode == stop ]]; then advance_source; fi
    latest=$(read_marker primary orders)
    [[ $latest =~ $stamp && -s $backup/backup_manifest ]]
    printf '%s %s %s %s %s\n' "$marker" "$point" "$latest" "$manifest" "$bytes"
}

# The last backup is retained. Further commits have no corresponding producer run.
advance_source() {
    query primary orders <<'SQL'
UPDATE sage.snapshots SET collected_at = clock_timestamp();
UPDATE sage.snapshots SET collected_at = clock_timestamp();
SQL
}

cleanup_copy() {
    phase=9
    [[ -d $claim && ! -L $claim && $(<"$claim/path") == "$work" ]]
    if [[ -e $data/postmaster.pid ]]; then
        [[ $(realpath -e "$data") == "$data" && $(realpath -e "$socket") == "$socket" ]]
        "${restored_ctl[@]}" -m fast stop >/dev/null
    fi
    [[ ! -e $socket/.s.PGSQL.56079 && ! -e $data/postmaster.pid ]]
    if [[ -d $socket ]]; then rmdir -- "$socket"; fi
    if [[ -d $data ]]; then remove_tree "$data"; fi
    rm -- "$claim/path"
    rmdir -- "$claim"
    no_copy
    pg_verifybackup "$backup" >"$work/original" 2>&1
    [[ $(sha256sum "$backup/backup_manifest" | cut -d' ' -f1) == "$(<"$root/manifest")" ]]
    printf 'ok\n' >"$work/destroyed"
}

corrupt_file() {
    local rel file size offset bit raw byte altered
    rel=$(<"$root/target")
    [[ $rel =~ ^base/[0-9]+/[0-9]+$ ]]
    grep -Eq "\"Path\"[[:space:]]*:[[:space:]]*\"$rel\"" "$data/backup_manifest"
    file=$data/$rel
    [[ -s $file && $(realpath -e "$file") == "$file" ]]
    size=$(stat -c %s "$file")
    read -r bit raw <"$root/offset"
    offset=$((raw % size))
    byte=$(od -An -tu1 -j "$offset" -N 1 "$file")
    altered=$((byte ^ (1 << bit)))
    printf '%b' "\\0$(printf '%03o' "$altered")" |
        dd of="$file" bs=1 seek="$offset" count=1 conv=notrunc status=none
    [[ $(od -An -tu1 -j "$offset" -N 1 "$file") -eq $altered ]]
    [[ $(od -An -tu1 -j "$offset" -N 1 "$backup/$rel") -eq $byte ]]
    printf '%s %s %s %s %s\n' "$rel" "$size" "$offset" "$((byte))" "$altered" \
        >"$work/fault-target"
}

reject_copy() {
    local mode=$1 log=$work/verify reason target start
    if pg_verifybackup "$data" >"$log" 2>&1; then return 1; fi
    read -r target start <"$work/fault-target"
    if [[ $mode == wal ]]; then
        grep -Ei "pg_waldump|$target|$start" "$log" |
            grep -Ei 'could not find|could not open|no such file|missing WAL' >/dev/null
        reason='missing WAL'
    else
        grep -F "$target" "$log" | grep -i 'checksum mismatch' >/dev/null
        reason='damaged file'
    fi
    printf '%s %s\n' "$mode" "$(<"$work/fault-target")" >"$work/probe"
    trap - EXIT
    cleanup_copy
    printf '%s\n' "$reason" >&2
    exit 1
}

restore() {
    local mode=$1 point=$2 db=orders dsn
    [[ $point =~ $stamp ]]
    no_copy
    mkdir "$claim"
    printf '%s\n' "$work" >"$claim/path"
    trap cleanup_copy EXIT
    mkdir "$socket" "$data"
    cp -a -- "$backup/." "$data/"
    cmp -s "$backup/backup_manifest" "$data/backup_manifest"
    phase=8
    case "$mode" in
        wal) lose_wal; reject_copy wal ;;
        damage) corrupt_file; reject_copy damage ;;
        wrong) db=sibling ;;
        clean|old|stop) ;;
        *) return 2 ;;
    esac
    pg_verifybackup "$data" >"$work/verify" 2>&1
    printf 'verified\n' >"$work/probe"
    "${restored_ctl[@]}" -l "$work/pg.log" \
        -o "-h '' -k $socket -p 56079 -c archive_mode=off -c hot_standby=off" \
        start </dev/null >/dev/null
    dsn="host=$socket port=56079 user=postgres dbname=$db sslmode=disable"
    printf '{"dsn":"%s","id":"g8-copy","recovery_point":"%s"}\n' "$dsn" "$point"
    trap - EXIT
}

if [[ $# == 3 && $1 =~ ^1[4-9]$ ]]; then host "$@"; fi
[[ -s $root/identity && -S $psock/.s.PGSQL.56078 ]]
readonly work=$(pwd -P)
case "$1" in
    prepare) [[ $# == 10 ]]; phase=5; shift; prepare "$@" ;;
    restore) [[ $# == 3 && $work == /tmp/TestG8Judge* ]]; phase=7; restore "$2" "$3" ;;
    destroy)
        [[ $# == 1 && $work == /tmp/TestG8Judge* && $SAGE_CLONE_ID == g8-copy ]]
        check_node restored postgres 56079
        cleanup_copy ;;
    *) exit 2 ;;
esac
