#!/usr/bin/env bash
# One disposable pair, invoked once by the hosted launch/retire wrapper.
set -euo pipefail
shopt -s inherit_errexit
export LC_ALL=C PATH=/usr/bin:/bin
readonly base=/opt/study/text-copy
readonly root=/var/lib/postgresql/astra-text
readonly src=$root/source dst=$root/target socket=$root/socket
fallback=0
mismatches=0

mismatch() {
    echo "TEXT failed $1"
    mismatches=1
}

fail() {
    echo "TEXT failed $1" >&2
    exit 1
}

isolation() {
    [[ $0 == "$base/run.sh" && $(id -un) == postgres ]] || fail 'wrong image or user'
    awk '
        $5 == "/" && $6 ~ /(^|,)ro(,|$)/ { root=1 }
        $5 == "/var/lib/postgresql" && / - tmpfs / { db=1 }
        $5 == "/tmp" && / - tmpfs / { tmp=1 }
        END { exit !(root && db && tmp) }
    ' /proc/self/mountinfo || fail 'require read-only root and both scratch mounts'
    awk '/:/ { if ($1 == "lo:") lo=1; else other=1 }
        END { exit (!lo || other) }
    ' /proc/net/dev || fail 'require offline container'
}

clean() {
    env -i PATH="$PATH" LC_ALL=C HOME="$root" "$@"
}

init() {
    local -a opts=()
    if [[ $1 != /usr/lib/postgresql/14/bin ]]; then opts+=(--locale-provider=libc); fi
    if ! clean "$1/initdb" -k --locale=C -E UTF8 "${opts[@]}" -D "$2" >"$2.init" 2>&1; then
        tail -c 1000 "$2.init" >&2
        fail 'cluster initialization failed'
    fi
    cat >>"$2/postgresql.conf" <<EOF
listen_addresses = ''
unix_socket_directories = '$socket'
port = $3
shared_buffers = '16MB'
max_connections = 40
EOF
}

cluster_id() {
    local id
    id=$(clean "$1/pg_controldata" "$2" | awk '/^Database system identifier:/ {print $NF}')
    [[ $id =~ ^[1-9][0-9]+$ ]] || fail 'missing cluster identity'
    printf '%s' "$id"
}

start() {
    if ! clean "$1/pg_ctl" -D "$2" -s -w -t 35 -l "$2.log" start; then
        tail -c 1000 "$2.log" >&2
        fail 'postmaster did not start'
    fi
}

stop() {
    if [[ -e $2/postmaster.pid ]]; then
        clean "$1/pg_ctl" -D "$2" -s -w -t 35 -m fast stop
    fi
}

sql() {
    local db=$2 port data id version
    case "$db" in
        postgres|astra_libc) ;;
        astra_icu) ((major >= 15)) || fail 'no ICU database on PG14' ;;
        *) fail 'unexpected database' ;;
    esac
    case "$1" in
        src) port=56078; data=$src; id=$old_id; version=$major ;;
        dst) port=56079; data=$dst; id=$new_id; version=19 ;;
        *) fail 'unexpected side' ;;
    esac
    shift 2
    clean "$new/psql" -XwqAt -h "$socket" -p "$port" -d "$db" -U postgres \
        -v ON_ERROR_STOP=1 -v VERBOSITY=verbose -v expected_db="$db" -v expected_id="$id" \
        -v major="$version" -v socket="$socket" -v data="$data" -v port="$port" \
        -f "$base/guard.sql" "$@"
}

blank() {
    local check
    start "$new" "$dst"
    check=$(sql dst postgres -f - <<'SQL'
SELECT (SELECT string_agg(datname, ',' ORDER BY datname) FROM pg_database),
       (SELECT string_agg(extname, ',' ORDER BY extname) FROM pg_extension);
SQL
    )
    echo "TEXT blank $1 $check"
    [[ $check == "$blank_state" ]] || fail 'target is not blank'
    stop "$new" "$dst"
}

seed() {
    local db
    sql src postgres -f - <<'SQL'
CREATE DATABASE astra_libc TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C';
SQL
    if ((major >= 15)); then
        sql src postgres -f - <<'SQL'
CREATE DATABASE astra_icu TEMPLATE template0 ENCODING 'UTF8'
    LOCALE_PROVIDER icu ICU_LOCALE 'und' LC_COLLATE 'C' LC_CTYPE 'C';
SQL
    fi
    for db in "${databases[@]}"; do
        sql src "$db" -f "$base/sample.sql"
    done
}

apply_stage() {
    local db=$2
    case $1 in
        carried) ;;
        reindex) sql dst "$db" -c 'REINDEX TABLE public.catalog' ;;
        regenerated)
            sql dst "$db" -c 'UPDATE public.catalog SET w=w' \
                -c 'VACUUM (INDEX_CLEANUP ON, ANALYZE) public.catalog' ;;
        refill)
            sql dst "$db" -f - <<'SQL'
UPDATE public.catalog SET app=to_tsvector('pg_catalog.simple',w);
VACUUM (INDEX_CLEANUP ON, ANALYZE) public.catalog;
SQL
            ;;
        *) fail 'unexpected target action' ;;
    esac
}

observe() {
    local stage=$1 side=$2 db result i
    local -a lines
    for db in "${databases[@]}"; do
        if [[ $side == dst ]]; then apply_stage "$stage" "$db"; fi
        result=$(sql "$side" "$db" -f "$base/snapshot.sql" -f "$base/queries.sql")
        mapfile -t lines <<<"$result"
        echo "TEXT state $stage $db ${lines[0]}"
        for ((i=1; i<${#lines[@]}; i++)); do
            printf 'TEXT query %s %s %s\n' "$stage" "$db" "${lines[i]}"
        done
        ((${#lines[@]} == ${#probes[@]} + 1)) || fail 'incomplete snapshot'
        check_state "$stage" "$db" "${lines[0]}"
        for i in "${!probes[@]}"; do
            check_query "$stage" "$db" "${probes[i]}" "${lines[i+1]}"
        done
    done
}

phase() {
    local label=$1 marker=$2 status=0 begin elapsed
    shift 2
    mkdir "$root/$label"
    cd "$root/$label"
    [[ ! -e $src/postmaster.pid && ! -e $dst/postmaster.pid ]] || fail 'running cluster'
    [[ $(cluster_id "$old" "$src") == "$old_id" ]] || fail 'wrong source'
    [[ $(cluster_id "$new" "$dst") == "$new_id" ]] || fail 'wrong target'
    begin=$(date +%s%3N)
    clean "$new/pg_upgrade" --copy -b "$old" -B "$new" -d "$src" -D "$dst" \
        --socketdir="$socket" -p 56078 -P 56079 -j 1 "$@" >run.log 2>&1 || status=$?
    elapsed=$(( $(date +%s%3N) - begin ))
    echo "TEXT phase $label rc=$status ms=$elapsed"
    if ((status != 0)) || ! grep -Fq "$marker" run.log; then
        tail -c 1500 run.log >&2
        fail "$label did not finish"
    fi
    echo "TEXT marker $marker"
    cd "$root"
}

# Retain independent fallback evidence if precheck, copy or a target assertion fails.
finish() {
    local status=$?
    trap - EXIT
    set +e
    stop "$new" "$dst" || status=1
    stop "$old" "$src" || status=1
    if ((fallback)); then
        (
            set -e
            start "$old" "$src"
            mismatches=0
            observe fallback src
            exit "$mismatches"
        )
        if (($? != 0)); then status=1; fi
        stop "$old" "$src" || status=1
    else
        status=1
    fi
    echo "TEXT finish PG$major status=$status source=$old_id target=$new_id"
    exit "$status"
}

[[ $# == 1 && $1 =~ ^1[4-8]$ ]] || fail 'expected one source major, PG14 through PG18'
readonly major=$1 old=/usr/lib/postgresql/$1/bin new=/usr/lib/postgresql/19/bin
isolation
source "$base/checks.sh"
mkdir "$root"
cd "$root"
mkdir "$socket"
init "$old" "$src" 56078
init "$new" "$dst" 56079
old_id=$(cluster_id "$old" "$src")
new_id=$(cluster_id "$new" "$dst")
[[ $old_id != "$new_id" ]] || fail 'expected distinct clusters'
readonly old_id new_id
databases=(astra_libc)
if ((major >= 15)); then databases+=(astra_icu); fi
readonly -a databases
libc=$(clean getconf GNU_LIBC_VERSION)
[[ $libc =~ ^glibc[[:space:]][0-9]+\.[0-9]+$ ]] || fail 'expected glibc version'
trap finish EXIT
echo "TEXT begin PG$major source=$old_id target=$new_id libc=${libc#glibc }"
check_transfer
exit "$mismatches"
