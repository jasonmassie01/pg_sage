#!/usr/bin/env bash
# Called only in a fresh, networkless hosted trial container for one server version.
set -euo pipefail
umask 077
[[ $# == 2 && $1 =~ ^1[4-9]$ && $2 =~ ^[a-f0-9]{64}$ ]]
readonly pg=$1 data=$HOME/cluster sock=/tmp/grammar-transitions
readonly binary=/opt/grammar/read.test
readonly -a query=(psql -XqAt -h "$sock" -p 56078 -U postgres -d postgres -v ON_ERROR_STOP=1)
readonly -a ctl=(pg_ctl -D "$data" -t 20 -w)
readonly probe="SELECT current_setting('server_version_num'),current_setting('listen_addresses'),
    current_setting('port'), current_setting('unix_socket_directories'),
    current_setting('data_directory'), (SELECT system_identifier FROM pg_control_system()),
    (SELECT count(*) FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres'),
    (SELECT count(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n
       ON n.oid=c.relnamespace WHERE n.nspname NOT LIKE 'pg_%'
       AND n.nspname <> 'information_schema')"

[[ $(stat -f -c %T "$HOME" /tmp) == $'tmpfs\ntmpfs' ]]
[[ $(sha256sum "$binary") == "$2  $binary" ]]
[[ ! -e $sock && ! -e $data ]]
mkdir "$sock"
initdb -D "$data" -E UTF8 --locale=C >/tmp/setup.log 2>&1
"${ctl[@]}" -l /tmp/pg.log -o "-h '' -k $sock -p 56078" start >/dev/null
[[ -S $sock/.s.PGSQL.56078 ]]
before=$("${query[@]}" -c "$probe")
IFS='|' read -r version listen port host actual cluster rest <<<"$before"
[[ $version =~ ^${pg}[0-9]{4}$ && -z $listen && $port == 56078 && $host == "$sock" ]]
[[ $actual == "$data" && $cluster =~ ^[0-9]{18,20}$ && $rest == '0|0' ]]
printf 'GRAMMAR_OPEN %s %s %s\n' "$version" "$cluster" "$2"
rc=0
GRAMMAR_PG_MAJOR=$pg "$binary" -test.run='^TestGrammar(Lint)?Transitions$' \
    -test.count=1 -test.v=test2json -test.coverprofile=/tmp/result.out \
    -test.parallel=1 -test.timeout=150s || rc=$?
[[ -s /tmp/result.out && $("${query[@]}" -c "$probe") == "$before" ]]
"${ctl[@]}" -m fast stop >/dev/null
printf 'GRAMMAR_STOP %s %s\n' "$version" "$cluster"
exit "$rc"
