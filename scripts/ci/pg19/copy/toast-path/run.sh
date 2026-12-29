#!/usr/bin/env bash
# One disposable pair, invoked once by the hosted launch/retire wrapper.
set -euo pipefail
shopt -s inherit_errexit
export LC_ALL=C PATH=/usr/bin:/bin
readonly base=/opt/study/toast-path
readonly root=/var/lib/postgresql/astra-path
readonly src=$root/source dst=$root/target socket=$root/socket
fallback=0
mismatches=0
fresh_storage=
original_storage=

fail() {
    echo "TOAST failed $1" >&2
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

storage() {
    local stage=$1 side=$2 db=$3 cid=$old_id codec=pglz method got rc=0
    local key="STORED|$major|$stage" file="$root/$stage.storage"
    if [[ $side == dst ]]; then cid=$new_id; codec=lz4; fi
    sql "$side" "$db" -f "$base/stored.sql" >"$file"
    awk -v prefix="$key" -v cluster="$cid" -v database="$db" -v codec="$codec" \
        -v ordinary="$file.ordinary" -v outside="$file.outside" \
        -f "$base/stored.awk" "$file" || rc=$?
    for method in ordinary outside; do
        got=$(fingerprint <"$file.$method")
        echo "$key|client|$method|20|$got"
        if [[ $got != "$digest" ]]; then rc=1; fi
    done
    echo "$key|status|$rc"
    if (( rc )); then mismatches=1; fi
}

guide_coverage() {
    awk -v stage="$1" '
        NR == 1 { if ($0 != "mode: atomic") exit 2; next }
        NF != 3 || $2 !~ /^[0-9]+$/ || $3 !~ /^[0-9]+$/ { exit 2 }
        {
            n=split($1, parts, "/")
            pkg=parts[n-1]
            if (pkg != "upgradecheck" && pkg != "pgversion") exit 2
            total[pkg]+=$2
            if ($3>0) hit[pkg]+=$2
        }
        END {
            if (!total["upgradecheck"] || !total["pgversion"]) exit 2
            for (pkg in total)
                printf "GUIDE coverage %s %s hits=%d total=%d\n",stage,pkg,hit[pkg]+0,total[pkg]
        }
    ' "$2"
}

guide() {
    local stage=$1 dir="$root/guide-$1" rc=0 checks=0
    mkdir "$dir"
    echo "GUIDE begin $stage PG$major source=$old_id sha=$fingerprint"
    clean env TRIAL_CONTAINER=offline-copy TRIAL_SOURCE="$old_id" TRIAL_MAJOR="$major" \
        TRIAL_STAGE="$stage" GOCOVERDIR="$dir" /opt/study/guide.test \
        -test.v -test.count=1 -test.run '^TestCompressionGuide$' -test.timeout=25s \
        -test.gocoverdir="$dir" -test.coverprofile="$dir/profile" >"$dir/log" 2>&1 || rc=$?
    sed 's/^/GUIDELOG /' "$dir/log"
    guide_coverage "$stage" "$dir/profile" || checks=$?
    echo "GUIDE end $stage rc=$rc checks=$checks"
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

blank() {
    local check
    check=$(sql dst postgres -f - <<'SQL'
SELECT (SELECT string_agg(datname, ',' ORDER BY datname) FROM pg_database),
       (SELECT string_agg(extname, ',' ORDER BY extname) FROM pg_extension);
SQL
    )
    [[ $check == 'postgres,template0,template1|plpgsql' ]] || fail 'target is not blank'
    echo "TOAST blank PG$major $1 $check"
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
    echo "TOAST phase PG$major $label rc=$status ms=$elapsed"
    if ((status != 0)) || ! grep -Fq "$marker" run.log; then
        tail -c 1500 run.log >&2
        fail "$label did not finish"
    fi
    echo "TOAST marker PG$major $marker"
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
            observe fallback src astra_path base
            guide fallback
            exit "$mismatches"
        )
        if (($? != 0)); then status=1; fi
        stop "$old" "$src" || status=1
    else
        status=1
    fi
    echo "TOAST finish PG$major status=$status source=$old_id target=$new_id"
    exit "$status"
}

[[ $# == 2 && $1 =~ ^1[4-8]$ && $2 =~ ^[0-9a-f]{64}$ ]] || fail 'source major and binary'
readonly fingerprint=$2
[[ $(sha256sum /opt/study/guide.test | cut -d ' ' -f 1) == "$2" ]] || fail 'wrong binary'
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
digest=$(client_digest)
readonly old_id new_id digest
trap finish EXIT
echo "TOAST begin PG$major source=$old_id target=$new_id"
start "$old" "$src"
sql src postgres -c 'CREATE DATABASE astra_path TEMPLATE template0'
sql src astra_path -f "$base/sample.sql"
observe before src astra_path base
fallback=1
guide before
observe source-stock src astra_path stock
observe source-reset src astra_path base
storage source src astra_path
stop "$old" "$src"
start "$new" "$dst"
blank before
stop "$new" "$dst"
phase check 'Clusters are compatible' --check
start "$old" "$src"
observe between src astra_path base
guide between
stop "$old" "$src"
start "$new" "$dst"
blank between
stop "$new" "$dst"
phase copy 'Upgrade Complete'
start "$new" "$dst"
target_matrix carried astra_path
storage carried dst astra_path
sql dst postgres -c 'CREATE DATABASE astra_fresh TEMPLATE template0'
sql dst astra_fresh -f "$base/sample.sql"
target_matrix fresh astra_fresh
storage fresh dst astra_fresh
exit "$mismatches"
