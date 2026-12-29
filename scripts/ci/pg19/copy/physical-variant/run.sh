#!/usr/bin/env bash
# One disposable pair, invoked once by the hosted launch/retire wrapper.
set -euo pipefail
shopt -s inherit_errexit
export LC_ALL=C PATH=/usr/bin:/bin
readonly base=/opt/study/physical-variant
readonly root=/var/lib/postgresql/astra-variant
readonly src=$root/source dst=$root/target socket=$root/socket
fallback=0
mismatches=0

mismatch() {
    echo "PATH failed $1"
    mismatches=1
}

fail() {
    echo "PATH failed $1" >&2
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
    clean "$1/initdb" -k --locale=C -E UTF8 -D "$2" >"$2.init" 2>&1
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
    case "$1:$db" in
        src:postgres|src:astra_path) port=56078; data=$src; id=$old_id; version=$major ;;
        dst:postgres|dst:astra_path|dst:astra_fresh)
            port=56079; data=$dst; id=$new_id; version=19 ;;
        *) fail 'unexpected database or side' ;;
    esac
    shift 2
    clean "$new/psql" -XwqAt -h "$socket" -p "$port" -d "$db" -U postgres \
        -v ON_ERROR_STOP=1 -v VERBOSITY=verbose -v expected_db="$db" -v expected_id="$id" \
        -v major="$version" -v socket="$socket" -v data="$data" -v port="$port" \
        -f "$base/guard.sql" "$@"
}

packages() {
    local actual row
    actual=$(sql "$1" "$2" -f "$base/paths.sql")
    while IFS= read -r row; do echo "PATH package $1/$2 $row"; done <<<"$actual"
    [[ $actual == "$3" ]] || mismatch "unexpected package paths on $1/$2"
}

blank() {
    local check
    check=$(sql dst postgres -f - <<'SQL'
SELECT (SELECT string_agg(datname, ',' ORDER BY datname) FROM pg_database),
       (SELECT string_agg(extname, ',' ORDER BY extname) FROM pg_extension);
SQL
    )
    packages dst postgres "$target_packages"
    echo "PATH blank $1 $check"
    [[ $check == "$blank_state" ]] || fail 'target is not blank'
}

snapshot() {
    local actual
    actual=$(sql "$2" "$3" -f "$base/snapshot.sql")
    printf 'PATH state %s %s/%s %s\n' "$1" "$2" "$3" "$actual"
    [[ $actual == "3|$digest|$4" ]] || mismatch "state mismatch at $1"
}

seed() {
    sql src postgres -c 'CREATE DATABASE astra_path TEMPLATE template0'
    sql src astra_path -f "$base/sample.sql" -f - <<'SQL'
CREATE EXTENSION astra_down VERSION '2.0';
CREATE EXTENSION astra_patch VERSION '1.0';
CREATE EXTENSION astra_nodefault VERSION '1.0';
SQL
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
    echo "PATH phase $label rc=$status ms=$elapsed"
    if ((status != 0)) || ! grep -Fq "$marker" run.log; then
        tail -c 1500 run.log >&2
        fail "$label did not finish"
    fi
    echo "PATH marker $marker"
    cd "$root"
}

inspect_script() {
    local file=$root/$1/update_extensions.sql sum line
    if [[ ! -e $file && ! -L $file ]]; then
        [[ $1 == check ]] || mismatch 'missing update script'
        return
    fi
    [[ -f $file && ! -L $file ]] || fail 'unexpected proposal file type'
    # Report what the binary wrote. Never execute its proposals.
    sum=$(sha256sum "$file" | awk '{print $1}')
    echo "PATH generated sha256=$sum"
    while IFS= read -r line || [[ -n $line ]]; do
        printf 'PATH script %s\n' "$line"
    done <"$file"
    [[ $1 == copy ]] || mismatch 'precheck proposed extension updates'
    [[ $(tail -c 1 "$file" | wc -l) == 1 ]] || mismatch 'missing final proposal newline'
    expected_script "$file" || mismatch 'unexpected generated update script'
}

attempt() {
    local op=$1 name=$2 status=0 db creating log=$root/$1-$2.log measured
    case "$op" in
        create) db=astra_fresh; creating=true ;;
        update) db=astra_path; creating=false ;;
        *) fail 'unknown operation' ;;
    esac
    case "$name" in
        astra_down|astra_patch|astra_nodefault) ;;
        *) fail 'unknown extension' ;;
    esac
    sql dst "$db" -v ext="$name" -v creating="$creating" -f - >"$log" 2>&1 <<'SQL' || status=$?
\echo ready
\if :creating
    CREATE EXTENSION :"ext";
\else
    ALTER EXTENSION :"ext" UPDATE;
\endif
\echo :SQLSTATE
SQL
    if ((status == 0)); then
        measured=$(sed -nE '/^[0-9A-Z]{5}$/p' "$log")
    else
        measured=$(sed -nE 's/.*ERROR:[[:space:]]+([0-9A-Z]{5}):.*/\1/p' "$log")
    fi
    printf 'PATH %s %s rc=%s state=%s\n' "$op" "$name" "$status" "${measured:-unknown}"
    if ! grep -Fxq ready "$log"; then
        tail -c 1200 "$log" >&2
        fail 'session guard did not complete'
    fi
    if [[ $status != "$3" || $measured != "$4" ]]; then
        tail -c 1200 "$log" >&2
        mismatch "unexpected $op result for $name"
    fi
    snapshot "${op}_$name" dst "$db" "$5"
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
            snapshot fallback src astra_path "$initial"
            exit "$mismatches"
        )
        if (($? != 0)); then status=1; fi
        stop "$old" "$src" || status=1
    else
        status=1
    fi
    echo "PATH finish PG$major status=$status source=$old_id target=$new_id"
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
digest=$(printf '%s' '1:red|2:blue|3:green' | sha256sum | awk '{print $1}')
readonly old_id new_id digest
trap finish EXIT
echo "PATH begin PG$major source=$old_id target=$new_id"
check_transfer
check_operations
exit "$mismatches"
