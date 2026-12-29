#!/usr/bin/env bash
# One disposable pair, invoked once by the hosted launch/retire wrapper.
set -euo pipefail
shopt -s inherit_errexit
export LC_ALL=C PATH=/usr/bin:/bin
readonly base=/opt/study/stats-copy
readonly root=/var/lib/postgresql/astra-stats
readonly src=$root/source dst=$root/target socket=$root/socket
fallback=0
mismatches=0

fail() {
    echo "STATS failed $1" >&2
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
autovacuum = off
track_counts = on
max_parallel_workers_per_gather = 0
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
    case "$1:$db" in
        src:postgres|src:stats_lab) port=56078; data=$src; id=$old_id; version=$major ;;
        dst:postgres|dst:stats_lab)
            port=56079; data=$dst; id=$new_id; version=19 ;;
        *) fail 'unexpected database or side' ;;
    esac
    shift 2
    clean "$new/psql" -XwqAt -h "$socket" -p "$port" -d "$db" -U postgres \
        -P null='~' -v ON_ERROR_STOP=1 -v VERBOSITY=verbose \
        -v expected_db="$db" -v expected_id="$id" \
        -v major="$version" -v socket="$socket" -v data="$data" -v port="$port" \
        -f "$base/guard.sql" "$@"
}

blank() {
    local check
    check=$(sql dst postgres -f - <<'SQL'
SELECT (SELECT string_agg(datname, ',' ORDER BY datname) FROM pg_database),
       (SELECT string_agg(extname, ',' ORDER BY extname) FROM pg_extension);
SQL
    )
    [[ $check == 'postgres,template0,template1|plpgsql' ]] || fail 'target is not blank'
    echo "STATS blank PG$major $mode $1 $check"
}

phase() {
    local label=$1 marker=$2 status=0 begin elapsed
    shift 2
    mkdir "$root/$label"
    cd "$root/$label"
    [[ ! -e $src/postmaster.pid && ! -e $dst/postmaster.pid ]] || fail 'running cluster'
    [[ $(cluster_id "$old" "$src") == "$old_id" ]] || fail 'wrong source'
    [[ $(cluster_id "$new" "$dst") == "$new_id" ]] || fail 'wrong target'
    echo "STATS options PG$major $mode $label --copy --retain ${options[*]} $*"
    begin=$(date +%s%3N)
    clean "$new/pg_upgrade" --copy --retain "${options[@]}" \
        -b "$old" -B "$new" -d "$src" -D "$dst" \
        --socketdir="$socket" -p 56078 -P 56079 -j 1 "$@" >run.log 2>&1 || status=$?
    elapsed=$(( $(date +%s%3N) - begin ))
    echo "STATS phase PG$major $mode $label rc=$status ms=$elapsed"
    echo "STATS raw PG$major $mode $label bytes=$(wc -c <run.log)"
    base64 -w 2048 run.log | sed "s/^/STATSLOG|$major|$mode|$label|/"
    if ((status != 0)) || ! grep -Fq "$marker" run.log; then
        tail -c 1500 run.log >&2
        fail "$label did not finish"
    fi
    echo "STATS marker PG$major $mode $marker"
    diagnostics "$label"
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
            plan fallback
            exit "$mismatches"
        )
        if (($? != 0)); then status=1; fi
        stop "$old" "$src" || status=1
    else
        status=1
    fi
    echo "STATS finish PG$major $mode status=$status source=$old_id target=$new_id"
    exit "$status"
}

[[ $# == 3 && $1 =~ ^1[4-8]$ && $3 =~ ^[0-9a-f]{64}$ ]] || fail 'source major, mode and pin'
readonly fingerprint=$3
[[ $(sha256sum /opt/study/plan.test | cut -d ' ' -f 1) == "$3" ]] || fail 'wrong planner'
readonly major=$1 old=/usr/lib/postgresql/$1/bin new=/usr/lib/postgresql/19/bin mode=$2
case "$mode" in
    default) options=() ;;
    omitted) options=(--no-statistics) ;;
    *) fail 'unknown transfer mode' ;;
esac
isolation
source "$base/checks.sh"
source "$base/criteria.sh"
source "$base/plan.sh"
mkdir "$root"
cd "$root"
mkdir "$socket"
init "$old" "$src" 56078
init "$new" "$dst" 56079
old_id=$(cluster_id "$old" "$src")
new_id=$(cluster_id "$new" "$dst")
[[ $old_id != "$new_id" ]] || fail 'expected distinct clusters'
readonly old_id new_id
trap finish EXIT
echo "STATS begin PG$major $mode source=$old_id target=$new_id"
for tool in "$old/postgres" "$new/postgres" "$new/pg_upgrade" "$new/pg_dump" \
            "$new/vacuumdb" "$new/psql"; do
    clean "$tool" --version
done
client_model >"$root/expected"
start "$old" "$src"
sql src postgres -c 'CREATE DATABASE stats_lab TEMPLATE template0'
sql src stats_lab -f "$base/seed.sql"
observe before src
fallback=1
plan before
if ((mismatches)); then echo "STATS unqualified PG$major $mode baseline"; fi
stop "$old" "$src"
start "$new" "$dst"
blank before
stop "$new" "$dst"
phase check 'Clusters are compatible' --check
start "$old" "$src"
observe between src
plan between
stop "$old" "$src"
start "$new" "$dst"
blank between
stop "$new" "$dst"
phase copy 'Upgrade Complete'
start "$new" "$dst"
observe pristine dst
refresh missing --analyze-in-stages --missing-stats-only
observe missing dst
refresh final --analyze-only
observe final dst
stop "$new" "$dst"
start "$new" "$dst"
observe restart dst
exit "$mismatches"
