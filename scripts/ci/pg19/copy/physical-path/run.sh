#!/usr/bin/env bash
# One disposable pair, invoked once by the hosted launch/retire wrapper.
set -euo pipefail
shopt -s inherit_errexit
export LC_ALL=C PATH=/usr/bin:/bin
readonly base=/opt/study/physical-path
readonly root=/var/lib/postgresql/astra-path
readonly src=$root/source dst=$root/target socket=$root/socket
readonly want_old='astra_abort=1.0,astra_island=1.0,astra_link=1.0|1|1|1'
readonly want_step='astra_abort=1.0,astra_island=1.0,astra_link=2.0|1|1|2'
readonly want_fresh='astra_abort=2.0,astra_island=2.0,astra_link=2.0|2|2|2'
fallback=0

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

paths() {
    local actual expected
    actual=$(sql "$1" "$2" -f "$base/paths.sql")
    expected='astra_abort|2.0|1.0,2.0|1.0--2.0
astra_island|2.0|1.0,2.0|unreachable
astra_link|2.0|1.0,2.0|1.0--2.0'
    [[ $actual == "$expected" ]] || fail "unexpected package paths on $1/$2"
    while IFS= read -r row; do echo "PATH package $1/$2 $row"; done <<<"$actual"
}

blank() {
    local check
    check=$(sql dst postgres -f - <<'SQL'
SELECT (SELECT string_agg(datname, ',' ORDER BY datname) FROM pg_database),
       (SELECT string_agg(extname, ',' ORDER BY extname) FROM pg_extension);
SQL
    )
    [[ $check == 'postgres,template0,template1|plpgsql' ]] || fail 'target is not blank'
    paths dst postgres
    echo "PATH blank $1 $check"
}

snapshot() {
    local actual
    actual=$(sql "$2" "$3" -f "$base/snapshot.sql")
    printf 'PATH state %s %s/%s %s\n' "$1" "$2" "$3" "$actual"
    [[ $actual == "3|$digest|$4" ]] || fail "state mismatch at $1"
}

seed() {
    sql src postgres -c 'CREATE DATABASE astra_path TEMPLATE template0'
    sql src astra_path -f "$base/sample.sql" -f - <<'SQL'
CREATE EXTENSION astra_link VERSION '1.0';
CREATE EXTENSION astra_island VERSION '1.0';
CREATE EXTENSION astra_abort VERSION '1.0';
SQL
    paths src astra_path
    snapshot before src astra_path "$want_old"
    fallback=1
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
    local file=$root/copy/update_extensions.sql sum line
    [[ -s $file && -f $file && ! -L $file ]] || fail 'missing update script'
    # Record only the syntax of the three known fixtures before grading it.
    # Generated text is never used as input to psql or to the shell.
    awk '
        length($0) < 100 && $0 ~ /^[a-zA-Z0-9_" ;\\]+$/ &&
            $0 ~ /astra_(path|link|island|abort)/ {
                print "PATH layout", NR, $0
                next
            }
        { print "PATH layout", NR, "other record length", length($0) }
    ' "$file"
    # Literal allowlist, read only. Feed no generated text to psql or a shell.
    awk '
        NR == 1 && $0 == "\\connect astra_path" { connected=1; next }
        $0 == "ALTER EXTENSION astra_link UPDATE;" { link++; next }
        $0 == "ALTER EXTENSION astra_island UPDATE;" { island++; next }
        $0 == "ALTER EXTENSION astra_abort UPDATE;" { aborts++; next }
        END { exit !(NR == 4 && connected && link == 1 && island == 1 && aborts == 1) }
    ' "$file" || fail 'unexpected generated update script'
    sum=$(sha256sum "$file" | awk '{print $1}')
    echo "PATH generated sha256=$sum"
    while IFS= read -r line; do printf 'PATH script %s\n' "$line"; done <"$file"
}

fresh() {
    sql dst postgres -c 'CREATE DATABASE astra_fresh TEMPLATE template0'
    sql dst astra_fresh -f "$base/sample.sql" -f - <<'SQL'
CREATE EXTENSION astra_link;
CREATE EXTENSION astra_island;
CREATE EXTENSION astra_abort;
SQL
    snapshot fresh dst astra_fresh "$want_fresh"
}

update_one() {
    local status=0 log=$root/$1.log code expected measured
    case $1 in
        astra_link) code=00000; expected= ;;
        astra_island) code=22023; expected='extension "astra_island" has no update path' ;;
        astra_abort) code=22012; expected='division by zero' ;;
        *) fail 'unknown extension' ;;
    esac
    sql dst astra_path -v ext="$1" -f - >"$log" 2>&1 <<'SQL' || status=$?
ALTER EXTENSION :"ext" UPDATE TO '2.0';
\echo :SQLSTATE
SQL
    if [[ $code == 00000 ]]; then
        measured=$(<"$log")
        ((status == 0)) || { tail -c 1200 "$log" >&2; fail "$1 update failed"; }
    else
        measured=$(sed -nE 's/.*ERROR:[[:space:]]+([0-9A-Z]{5}):.*/\1/p' "$log")
        if ((status != 3)) || ! grep -Fq "$expected" "$log"; then
            tail -c 1200 "$log" >&2
            fail "$1 returned a different error"
        fi
    fi
    [[ $measured == "$code" ]] || { tail -c 1200 "$log" >&2; fail "wrong SQLSTATE for $1"; }
    echo "PATH update $1 rc=$status state=$measured"
    snapshot "$1" dst astra_path "$want_step"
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
            snapshot fallback src astra_path "$want_old"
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
start "$old" "$src"
seed
stop "$old" "$src"
start "$new" "$dst"
blank before
stop "$new" "$dst"
phase check 'Clusters are compatible' --check
[[ ! -e $root/check/update_extensions.sql ]] || fail 'precheck proposed extension updates'
start "$old" "$src"
snapshot between src astra_path "$want_old"
stop "$old" "$src"
start "$new" "$dst"
blank between
stop "$new" "$dst"
phase copy 'Upgrade Complete'
inspect_script
start "$new" "$dst"
snapshot carried dst astra_path "$want_old"
paths dst astra_path
fresh
update_one astra_link
update_one astra_island
update_one astra_abort
snapshot retained dst astra_fresh "$want_fresh"
