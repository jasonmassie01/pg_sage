#!/usr/bin/env bash
# Native, disposable pair for comparison of conflicting INSERTs.
set -euo pipefail
shopt -s inherit_errexit
export LC_ALL=C PATH=/usr/bin:/bin
readonly base=/opt/study/row-lock-copy
readonly root=/var/lib/postgresql/astra-row
readonly src=$root/source dst=$root/target socket=$root/socket
mismatches=0
a_pid=
b_pid=

mismatch() {
    echo "LOCK failed PG$pg $mode $form $1"
    mismatches=1
}

fail() {
    echo "LOCK failed $1" >&2
    exit 1
}

isolation() {
    [[ $0 == "$base/run.sh" && $(id -un) == postgres ]] || fail 'wrong image or user'
    awk '
        $5 == "/" && $6 ~ /(^|,)ro(,|$)/ { root=1 }
        $5 == "/var/lib/postgresql" && / - tmpfs / { db=1 }
        $5 == "/tmp" && / - tmpfs / { tmp=1 }
        END { exit !(root && db && tmp) }
    ' /proc/self/mountinfo || fail 'require read-only root and scratch mounts'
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

stop() {
    if [[ -e $2/postmaster.pid ]]; then
        clean "$1/pg_ctl" -D "$2" -s -w -t 15 -m fast stop || return 1
    fi
    [[ ! -e $2/postmaster.pid ]]
}

study() {
    local pg=$1 bin=$2 data=$3 port=$4 system_id=$5
    local holder observer original location reply outcome value
    if ! clean "$bin/pg_ctl" -D "$data" -s -w -t 20 -l "$data.log" start; then
        tail -c 1000 "$data.log" >&2
        fail 'postmaster did not start'
    fi
    open_clients
    seed
    check_matrix
    close_clients
    stop "$bin" "$data" || fail 'postmaster did not stop'
    echo "LOCK closed PG$pg clients=2 stopped=1"
}

finish() {
    local status=$? pid
    trap - EXIT
    set +e
    exec 3>&- 4<&- 5>&- 6<&-
    stop "$new" "$dst" || status=1
    stop "$old" "$src" || status=1
    for pid in "$a_pid" "$b_pid"; do
        if [[ -n $pid ]]; then
            wait "$pid"
            status=1
        fi
    done
    echo "LOCK finish PG$major status=$status source=$old_id target=$new_id"
    exit "$status"
}

[[ $# == 1 && $1 =~ ^1[4-8]$ ]] || fail 'expected one source major, PG14 through PG18'
readonly major=$1 old=/usr/lib/postgresql/$1/bin new=/usr/lib/postgresql/19/bin
isolation
source "$base/checks.sh"
source "$base/clients.sh"
source "$base/cases.sh"
snapshot_sql=$(<"$base/snapshot.sql")
readonly snapshot_sql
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
echo "LOCK begin PG$major source=$old_id target=$new_id"
study "$major" "$old" "$src" 56078 "$old_id"
study 19 "$new" "$dst" 56079 "$new_id"
exit "$mismatches"
