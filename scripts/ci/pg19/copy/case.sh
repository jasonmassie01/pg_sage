#!/usr/bin/env bash
# One fixture per disposable, offline Linux container. The host grades observations.
set -euo pipefail
shopt -s inherit_errexit
export LC_ALL=C PATH=/usr/bin:/bin

fail() {
    printf 'case: %s\n' "$1" >&2
    exit 1
}

[[ $# == 4 ]] || fail 'expected MAJOR SCOPE NAME VALUE'
readonly major=$1 scope=$2 setting=$3 value=$4
readonly root=/var/lib/postgresql/astra
readonly src="$root/source" dst="$root/target" socket="$root/socket"
readonly old=/usr/lib/postgresql/"$major"/bin new=/usr/lib/postgresql/19/bin
fallback=0

validate() {
    [[ $major =~ ^1[4-8]$ ]] || fail 'expected PostgreSQL 14 through 18'
    case $scope in
        none)
            [[ $setting == none && $value == none ]] || fail 'unexpected control setting'
            ;;
        temp|both)
            [[ $setting == escape_string_warning && $value == on ]] ||
                fail 'unexpected temporary setting'
            ;;
        database|routine)
            case "$major:$setting:$value" in
                1[4-8]:work_mem:8MB|1[4-8]:standard_conforming_strings:on|\
                1[4-8]:standard_conforming_strings:off|1[4-8]:escape_string_warning:on|\
                1[4-8]:escape_string_warning:off|1[45]:force_parallel_mode:on|\
                1[6-8]:debug_parallel_query:on) ;;
                *) fail 'unexpected setting, value or source version' ;;
            esac
            ;;
        *) fail 'unexpected scope' ;;
    esac
}

isolation() {
    [[ ${BASH_SOURCE[0]} == /opt/study/case.sh && $(id -un) == postgres ]] ||
        fail 'run only in the study container as postgres'
    awk '
        $5 == "/" && $6 ~ /(^|,)ro(,|$)/ { root = 1 }
        $5 == "/var/lib/postgresql" && / - tmpfs / { db = 1 }
        $5 == "/tmp" && / - tmpfs / { tmp = 1 }
        END { exit !(root && db && tmp) }
    ' /proc/self/mountinfo || fail 'expected a read-only root and both scratch mounts'
    awk '/:/ { if ($1 == "lo:") lo = 1; else other = 1 }
        END { exit (!lo || other) }
    ' /proc/net/dev || fail 'expected loopback only'
}

clean() {
    env -i PATH="$PATH" LC_ALL=C HOME="$root" "$@"
}

emit() {
    [[ $2 != *$'\n'* && $2 != *$'\r'* ]] || fail "multiple lines for $1"
    printf 'OBS %s=%s\n' "$1" "$2" >&3
}

init() {
    clean "$1/initdb" -k --locale=C -E UTF8 -D "$2"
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
    id=$(clean "$1/pg_controldata" "$2" | awk '/^Database system identifier:/ { print $NF }')
    [[ $id =~ ^[1-9][0-9]+$ ]] || fail 'invalid cluster identifier'
    printf '%s' "$id"
}

start() {
    if ! clean "$1/pg_ctl" -D "$2" -w -t 35 -l "$2.log" start; then
        tail -c 1500 "$2.log"
        fail 'server did not start'
    fi
}

stop() {
    if [[ -e $2/postmaster.pid ]]; then
        clean "$1/pg_ctl" -D "$2" -w -t 35 -m fast stop
    fi
}

sql() {
    local port=$1 db=$2
    shift 2
    clean "$new/psql" -XwqAt -v ON_ERROR_STOP=1 -h "$socket" -p "$port" -d "$db" "$@"
}

seed() {
    sql 56078 postgres -c 'CREATE DATABASE astra_notes'
    sql 56078 astra_notes -f - <<'SQL'
CREATE FUNCTION public.measure() RETURNS TABLE(
    answer integer, mode text, escape_val text, parallel_val text, mem text
) LANGUAGE sql AS $$
    SELECT 137, current_setting('standard_conforming_strings', true),
           current_setting('escape_string_warning', true),
           coalesce(current_setting('debug_parallel_query', true),
                    current_setting('force_parallel_mode', true)),
           (SELECT setting FROM pg_settings WHERE name='work_mem')
$$;
CREATE TABLE public.sample(k integer PRIMARY KEY, v text NOT NULL);
INSERT INTO public.sample
    SELECT k, repeat('x', k % 7) || k::text FROM generate_series(1,128) AS g(k);
SQL
    case $scope in
        database)
            sql 56078 astra_notes -v name="$setting" -v val="$value" -f - <<'SQL'
ALTER DATABASE astra_notes SET :"name" TO :'val';
SQL
            ;;
        routine|both)
            sql 56078 astra_notes -v name="$setting" -v val="$value" -f - <<'SQL'
ALTER FUNCTION public.measure() SET :"name" TO :'val';
SQL
            ;;
    esac
}

routine() {
    local values
    if ! values=$(sql "$1" astra_notes -f - <<'SQL'
SELECT json_build_object(
    'answer', m.answer, 'inside', json_build_object('mem', m.mem, 'mode', m.mode,
        'escape', m.escape_val, 'parallel', m.parallel_val))
FROM public.measure() m;
SQL
    ); then
        echo 'routine call failed' >&2
        values=
    fi
    # Keep independent table evidence if a routine call fails or returns no row.
    if [[ -z $values || $values == *$'\n'* ]]; then
        values='{"answer":null,"inside":null}'
    fi
    printf '%s' "$values"
}

snapshot() {
    local key=$1 port=$2 version=$3 dir=$4 id=$5 result called
    result=$(sql "$port" astra_notes -v port="$port" -v major="$version" -v dir="$dir" \
        -v socket="$socket" -v id="$id" -f - <<'SQL'
SELECT json_build_object(
    'id', ctl.system_identifier::text,
    'version', current_setting('server_version_num')::int,
    'db', current_database(), 'rows', a.n, 'digest', a.digest,
    'temp', (SELECT count(*) FROM pg_proc WHERE proname = 'measure'
             AND (pronamespace = pg_my_temp_schema() OR pg_is_other_temp_schema(pronamespace))),
    'dat', ARRAY(SELECT unnest(setconfig) FROM pg_db_role_setting
                 WHERE setdatabase = d.oid AND setrole = 0 ORDER BY 1),
    'fn', COALESCE((SELECT proconfig FROM pg_proc
                    WHERE oid = to_regprocedure('public.measure()')), ARRAY[]::text[]),
    'mode', current_setting('standard_conforming_strings', true),
    'escape', current_setting('escape_string_warning', true),
    'parallel', COALESCE(current_setting('debug_parallel_query', true),
                         current_setting('force_parallel_mode', true)),
    'mem', (SELECT setting FROM pg_settings WHERE name = 'work_mem')
)
FROM pg_control_system() ctl CROSS JOIN pg_database d CROSS JOIN (
    SELECT count(*) AS n, encode(sha256(convert_to(
        string_agg(k::text || ':' || v, '|' ORDER BY k), 'UTF8')), 'hex') AS digest
    FROM public.sample
) a
WHERE ctl.system_identifier::text = :'id' AND d.datname = current_database()
    AND current_database() = 'astra_notes' AND NOT pg_is_in_recovery()
    AND current_setting('server_version_num')::int / 10000 = :'major'::int
    AND current_setting('port') = :'port' AND current_setting('data_directory') = :'dir'
    AND current_setting('unix_socket_directories') = :'socket'
    AND inet_client_addr() IS NULL AND inet_server_addr() IS NULL
    AND current_setting('listen_addresses') = '' AND current_setting('data_checksums') = 'on'
    AND d.datcollate = 'C' AND d.datctype = 'C' AND pg_encoding_to_char(d.encoding) = 'UTF8';
SQL
    )
    [[ -n $result ]] || fail "unexpected cluster or configuration at $key"
    called=$(routine "$port")
    result="${result%\}},${called#\{}"
    emit "$key" "$result"
    case $key in
        before) original=$result ;;
        between) [[ $result == "$original" ]] || fail 'source changed after precheck' ;;
    esac
}

probe() {
    local key=$1 bin=$1 result
    shift
    if [[ $key == temporary ]]; then bin=candidate; fi
    result=$(clean GOCOVERDIR="/tmp/$bin" "/opt/study/$bin" "$@")
    [[ -n $result ]] || fail "missing output from $key"
    emit "$key" "$result"
}

wait_for_drop() {
    local remaining attempt
    for ((attempt=0; attempt<50; attempt++)); do
        remaining=$(sql 56078 astra_notes -f - <<'SQL'
SELECT count(*) FROM pg_proc WHERE proname = 'measure'
    AND (pronamespace = pg_my_temp_schema() OR pg_is_other_temp_schema(pronamespace));
SQL
        )
        if [[ $remaining == 0 ]]; then return; fi
        sleep 0.1
    done
    fail 'temporary function remained after its session ended'
}

measure() {
    snapshot before 56078 "$major" "$src" "$old_id"
    if [[ $scope == temp || $scope == both ]]; then
        probe temporary temp
        wait_for_drop
    fi
    probe release
    probe candidate
    snapshot observed 56078 "$major" "$src" "$old_id"
}

# Prefer the first diagnostic naming this setting and its matching restore command.
# Server logs can have the same error with STATEMENT instead of Command was.
diagnostic() {
    shopt -s globstar nullglob
    awk -v guc="$setting" '
        function save(    text, rank) {
            if (!err) return
            text = err (sql ? " Command was: " sql : "")
            gsub(/[[:space:]]+/, " ", text)
            rank = 1 + kind + (guc != "none" && index(text, guc) ? 4 : 0)
            if (rank > best) {
                best = rank
                selected = substr(text, 1, 1500)
            }
            sql = err = ""
            kind = lines = 0
        }
        FNR == 1 { save() }
        match($0, /(ERROR|FATAL):/) {
            save()
            err = substr($0, RSTART)
            next
        }
        err && /Command was:|STATEMENT:/ {
            kind = /Command was:/ ? 2 : 1
            sub(/^.*(Command was:|STATEMENT:)/, "")
            lines = 12
        }
        err && lines > 0 {
            sql = sql " " $0
            lines--
            if (/;[[:space:]]*$/ && !/pg_catalog\.binary_upgrade_/) save()
        }
        END { save(); print selected }
    ' "$1"/**/*.log
}

phase() {
    local key=$1 marker=$2 dir="$root/$1" begin ms rc=0 done=0 error=
    shift 2
    mkdir "$dir"
    cd "$dir"
    begin=$(date +%s%3N)
    clean "$new/pg_upgrade" --retain -b "$old" -B "$new" -d "$src" -D "$dst" \
        --socketdir="$socket" -p 56078 -P 56079 -j 1 "$@" >run.log 2>&1 || rc=$?
    ms=$(( $(date +%s%3N) - begin ))
    cd "$root"
    if [[ -d $dst/pg_upgrade_output.d ]]; then
        mv -T "$dst/pg_upgrade_output.d" "$dir/logs"
    fi
    if grep -Fq "$marker" "$dir/run.log"; then done=1; fi
    if ((rc)); then error=$(diagnostic "$dir"); fi
    emit "${key}_rc" "$rc"
    emit "${key}_ms" "$ms"
    emit "${key}_done" "$done"
    emit "${key}_error" "$error"
    phase_rc=$rc
}

# Even an incomplete target inspection must be followed by an independent source restart.
finish() {
    local rc=$?
    trap - EXIT
    set +e
    stop "$new" "$dst" || rc=1
    stop "$old" "$src" || rc=1
    if ((fallback)); then
        (
            set -e
            start "$old" "$src"
            snapshot fallback 56078 "$major" "$src" "$old_id"
        )
        if (( $? != 0 )); then rc=1; fi
        stop "$old" "$src" || rc=1
    fi
    if ((rc)); then tail -c 2048 "$root/case.log" >&4; fi
    exit "$rc"
}

validate
isolation
mkdir "$root"
cd "$root"
exec 3>&1 4>&2 >case.log 2>&1
trap finish EXIT
mkdir "$socket" /tmp/release /tmp/candidate
init "$old" "$src" 56078
init "$new" "$dst" 56079
old_id=$(cluster_id "$old" "$src")
new_id=$(cluster_id "$new" "$dst")
[[ $old_id != "$new_id" ]] || fail 'expected distinct clusters'
emit old_id "$old_id"
emit new_id "$new_id"
start "$old" "$src"
seed
measure
fallback=1
stop "$old" "$src"
phase check 'Clusters are compatible' --check
stop "$new" "$dst"
stop "$old" "$src"
start "$old" "$src"
snapshot between 56078 "$major" "$src" "$old_id"
stop "$old" "$src"
phase copy 'Upgrade Complete'
if ((phase_rc == 0)); then
    start "$new" "$dst"
    snapshot target 56079 19 "$dst" "$new_id"
fi
