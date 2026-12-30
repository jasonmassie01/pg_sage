# Source in a dedicated hosted server.sh case after DRILL_OPEN and before start_peer.
# The host checks both binaries' hashes before launch. Keep the raw capture private.
[[ ${BASH_SOURCE[0]} != "$0" && $pg == 19 && $3 == path && $started == 1 ]]
[[ $HOME == "$root" && $(stat -f -c %T "$root" /tmp) == $'tmpfs\ntmpfs' ]]
check_source

path_case() {
    local bin=$1 name=$2 log=/tmp/$1.log rc=0 hits=0
    local base='postgres://postgres@/postgres?host=%2Ftmp%2Fprimary&port=56078&sslmode=disable'
    [[ ! -e $log && ! -e /tmp/$bin.cover ]]
    SAGE_TEST_DATABASE_URL="$base" "/opt/drills/$bin.test" -test.run="^$name$" \
        -test.count=1 -test.parallel=1 -test.timeout=100s -test.v \
        -test.coverprofile="/tmp/$bin.cover" >"$log" 2>&1 || rc=$?
    grep -Eq 'SKIP|TODO|PENDING' "$log" || hits=$?
    if [[ $hits != 1 || $rc != 0 || ! -s /tmp/$bin.cover ]]; then
        printf 'DRILL_PATH_FAIL %s %d %d\n' "$bin" "$rc" "$hits" >&2
        grep -E '(scheduled|reported)_path_test\.go:[0-9]+:' "$log" |
            grep -Eiv '(postgres:|host=|dsn=|token=|password=)' |
            sed -n '1,4p' | cut -c1-180 | sed 's/^/DRILL_PATH_CHECK /' >&2 || true
        return 1
    fi
    [[ $(grep -cFx "=== RUN   $name" "$log") == 1 ]]
    [[ $(grep -cE "^--- PASS: $name \(" "$log") == 1 ]]
    grep -E '^coverage: [0-9.]+% of statements' "$log" |
        sed "s/^/DRILL_COVER $bin /"
    printf 'DRILL_PATH_PASS %s\n' "$name"
}

phase=5
path_case schedule TestHostedScheduledPath
no_copy
check_source
path_case api TestHostedReportPath
phase=6
finish_primary
trap - EXIT
grep -E '^DRILL_SCHEDULED [1-9][0-9]* [1-9][0-9]*$' /tmp/schedule.log
grep -E '^DRILL_(BACKUP|HISTORY) [A-Za-z0-9+/]+={0,2}$' /tmp/api.log
printf 'DRILL_STOP %s %s %s\n' "$version" "$cluster" "$digest"
exit 0
