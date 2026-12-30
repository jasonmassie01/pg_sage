#!/usr/bin/env bash
# One serial physical restore per fresh Go test work directory. Also sourced by server.sh.
set -euo pipefail
umask 077
export LC_ALL=C
readonly root=/var/lib/postgresql backup=/var/lib/postgresql/backup
readonly data=/var/lib/postgresql/restored socket=/tmp/restored
readonly claim=/var/lib/postgresql/claim
readonly -a restored_ctl=(pg_ctl -D "$data" -t 20 -w)

query() {
    local node=$1 db=$2 port
    shift 2
    case "$node" in
        primary) port=56078 ;;
        restored) port=56079 ;;
        *) return 1 ;;
    esac
    psql -XqAtw -F ' ' -v ON_ERROR_STOP=1 -h "/tmp/$node" -p "$port" -U postgres -d "$db" "$@"
}

check_node() {
    local node=$1 db=$2 port=$3 actual expected
    [[ -S /tmp/$node/.s.PGSQL.$port ]]
    actual=$(query "$node" "$db" <<'SQL'
SELECT current_setting('server_version_num'), system_identifier,
       current_setting('unix_socket_directories'), current_setting('port'),
       current_setting('data_directory'), current_setting('listen_addresses') = '',
       current_database(), pg_is_in_recovery()
FROM pg_control_system();
SQL
    )
    expected="$(<"$root/identity") /tmp/$node $port $root/$node t $db f"
    [[ $actual == "$expected" ]]
}

# Check every value independently of the product's sample and its row count tolerance.
rows() {
    query "$1" "$2" -v changed="$3" <<'SQL'
SET TIME ZONE 'UTC';
SET DateStyle = 'ISO, MDY';
SELECT count(*), md5(string_agg(row(id, amount, created_at)::text, E'\n' ORDER BY id))
FROM app.orders
HAVING count(*) = 2003 AND min(id) = 1 AND max(id) = 2003
   AND bool_and(amount = id * 10 + CASE WHEN id = :'changed'::int THEN 1 ELSE 0 END)
   AND bool_and(created_at = timestamptz '2020-01-01 00:00:00+00');
SQL
}

read_marker() {
    query "$1" "$2" <<'SQL'
SELECT to_char(max(collected_at) AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
FROM sage.snapshots HAVING count(*) = 1;
SQL
}

check_source() {
    check_node primary orders 56078
    [[ $(rows primary orders 0) == "$(<"$root/source")" ]]
    [[ $(read_marker primary orders) == "$(<"$root/latest")" ]]
}

remove_tree() {
    case "$1" in
        /var/lib/postgresql/primary|/var/lib/postgresql/backup|/var/lib/postgresql/restored) ;;
        *) return 1 ;;
    esac
    [[ -d $1 && ! -L $1 && $(realpath -e "$1") == "$1" ]]
    [[ $(stat -f -c %T "$1") == tmpfs && ! -e $1/postmaster.pid ]]
    rm -rf --one-file-system -- "$1"
    [[ ! -e $1 ]]
}

no_copy() {
    local path
    for path in "$claim" "$socket" "$data"; do
        [[ ! -e $path && ! -L $path ]]
    done
}

teardown() {
    phase=8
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
    check_source
    printf 'ok\n' >"$work/destroyed"
}

lose_wal() {
    local lsn segment file
    read -r lsn segment < <(awk '/^START WAL LOCATION:/ {print $4, substr($6,1,24)}' \
        "$data/backup_label")
    [[ $lsn =~ ^[0-9A-F]+/[0-9A-F]+$ && $segment =~ ^[0-9A-F]{24}$ ]]
    grep -Eq "\"Start-LSN\"[[:space:]]*:[[:space:]]*\"$lsn\"" "$data/backup_manifest"
    file="$data/pg_wal/$segment"
    [[ -s $file && $(realpath -e "$file") == "$file" ]]
    printf '%s %s\n' "$segment" "$lsn" >"$work/fault-target"
    rm -- "$file"
    [[ ! -e $file && -s $backup/pg_wal/$segment ]]
    pg_verifybackup --no-parse-wal "$data" >"$work/files.log" 2>&1
}

damage_order() {
    local rel file byte
    rel=$(<"$root/relation")
    [[ $rel =~ ^base/[0-9]+/[0-9]+$ ]]
    grep -Eq "\"Path\"[[:space:]]*:[[:space:]]*\"$rel\"" "$data/backup_manifest"
    file="$data/$rel"
    [[ -s $file && $(realpath -e "$file") == "$file" ]]
    byte=$(od -An -tu1 -j 128 -N 1 "$file")
    [[ $byte =~ ^[[:space:]]*[0-9]+$ ]]
    printf '%b' "\\0$(printf '%03o' "$((byte ^ 1))")" |
        dd of="$file" bs=1 seek=128 count=1 conv=notrunc status=none
    [[ $(od -An -tu1 -j 128 -N 1 "$file") -eq $((byte ^ 1)) ]]
    [[ $(od -An -tu1 -j 128 -N 1 "$backup/$rel") -eq $byte ]]
    printf '%s\n' "$rel" >"$work/fault-target"
}

reject_fault() {
    local mode=$1 reason segment start
    phase=5
    if pg_verifybackup "$data" >"$work/verifier.log" 2>&1; then
        echo 'verifier accepted altered backup' >&2
        exit 1
    fi
    case "$mode" in
        wal)
            read -r segment start <"$work/fault-target"
            grep -Ei "pg_waldump|$segment|$start" "$work/verifier.log" |
                grep -Ei 'could not find|could not open|no such file|missing WAL' >/dev/null
            reason='missing WAL' ;;
        damage)
            grep -F "$(<"$work/fault-target")" "$work/verifier.log" |
                grep -i 'checksum mismatch' >/dev/null
            reason='damaged file' ;;
    esac
    trap - EXIT
    teardown
    printf '%s 0 none\n' "$mode" >"$work/truth"
    printf '%s\n' "$reason" >"$work/fault"
    printf '%s\n' "$reason" >&2
    exit 1
}

open_copy() {
    local mode=$1 db=$2 key=$3 observed point dsn
    phase=5
    pg_verifybackup "$data" >"$work/verifier.log" 2>&1
    phase=6
    "${restored_ctl[@]}" -l "$work/server.log" \
        -o "-h '' -k $socket -p 56079 -c archive_mode=off -c hot_standby=off" \
        start </dev/null >/dev/null
    phase=7
    check_node restored "$db" 56079
    point=$(<"$root/point")
    [[ $(read_marker restored "$db") == "$(<"$root/marker")" ]]
    observed=$(rows restored "$db" "$key")
    [[ $observed =~ ^2003\ [a-f0-9]{32}$ ]]
    [[ $observed == "$(<"$root/$db.rows")" ]]
    if [[ $key == 0 ]]; then
        [[ $observed == "$(<"$root/source")" ]]
    else
        [[ $observed != "$(<"$root/source")" ]]
    fi
    check_source
    printf '%s %s\n' "$mode" "$observed" >"$work/truth"
    dsn="host=$socket port=56079 user=postgres dbname=$db sslmode=disable"
    printf '{"dsn":"%s","id":"astra-copy","recovery_point":"%s"}\n' "$dsn" "$point"
    trap - EXIT
}

restore_copy() {
    local mode=$1 db=orders key=0
    phase=2
    no_copy
    check_source
    [[ ! -e $work/truth && ! -e $work/destroyed && ! -e $work/fault ]]
    case "$mode" in
        stop)
            printf 'stop 0 none\n' >"$work/truth"
            printf 'ok\n' >"$work/destroyed"
            return 0 ;;
        near) db=nearcopy key=1000 ;;
        far) db=farcopy key=1001 ;;
        clean|wal|damage|stale|history) ;;
        *) return 2 ;;
    esac
    phase=3
    mkdir "$claim"
    printf '%s\n' "$work" >"$claim/path"
    trap teardown EXIT
    mkdir "$socket" "$data"
    cp -a -- "$backup/." "$data/"
    phase=4
    case "$mode" in
        wal) lose_wal; reject_fault wal ;;
        damage) damage_order; reject_fault damage ;;
        *) open_copy "$mode" "$db" "$key" ;;
    esac
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
    phase=1
    set -E
    trap 'printf "DRILL_COPY_FAIL %02d\n" "$phase" >&2' ERR
    work=$(pwd -P)
    readonly work
    [[ $work == /tmp/* && $work != /tmp/primary && $work != /tmp/restored ]]
    [[ $(stat -f -c %T "$root" /tmp) == $'tmpfs\ntmpfs' ]]
    case "${1-}" in
        restore) [[ $# == 2 ]]; restore_copy "$2" ;;
        destroy) [[ $# == 1 ]]; phase=8; check_node restored postgres 56079; teardown ;;
        *) exit 2 ;;
    esac
fi
