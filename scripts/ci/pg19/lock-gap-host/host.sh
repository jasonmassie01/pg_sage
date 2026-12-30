#!/usr/bin/env bash
# Only the hosted trial job may run this test. The database never listens on TCP.
set -euo pipefail
trap 'echo "U6 failed at line $LINENO" >&2' ERR
shopt -s inherit_errexit
umask 077
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${RUNNER_OS:-} == Linux && ${GITHUB_EVENT_NAME:-} == push && $# -le 1 ]]
[[ ${GITHUB_REPOSITORY:-} == jasonmassie01/pg_sage ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-say-c1 && $PWD == "$GITHUB_WORKSPACE" ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[1-9][0-9]{0,19}$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[1-9][0-9]{0,4}$ ]]
[[ ${GITHUB_SHA:-} =~ ^[0-9a-f]{40}$ && ${RUNNER_TEMP:-} == /* && -d $RUNNER_TEMP ]]
readonly profile=${1:-retained}
case "$profile" in
    retained)
        readonly fixture=pg19_cleared_default_fixture_test.go
        readonly selected=TestPG19ClearedDefaultDuringCatalogTimeout
        ;;
    session)
        readonly fixture=pg19_session_counts_fixture_test.go
        readonly selected='TestPG19(Mixed(ReportHistory|SettingEvidence)|'\
'Session(ActionCount|ScopeAdvice))'
        ;;
    cluster)
        readonly fixture=pg19_cluster_default_fixture_test.go
        readonly selected=TestPG19ClusterDefault
        ;;
    carry)
        readonly fixture=pg19_cluster_carry_fixture_test.go
        readonly selected=TestPG19ClusterCarry
        ;;
    *) exit 2 ;;
esac
readonly name=astra-u6-pg18-$profile-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT
readonly job=$RUNNER_TEMP/$name
readonly kit=scripts/ci/pg19/lock-gap-host
readonly package=github.com/pg-sage/sidecar/internal/upgradecheck
readonly base=docker.io/library/postgres:18-trixie
readonly socket=unix:///var/run/docker.sock
readonly label=astra.run=$name
readonly -a clean=(env -i PATH="$PATH" HOME="$job/home" LC_ALL=C)
readonly -a docker_cli=("${clean[@]}" docker --host "$socket")
readonly -a go_cli=("${clean[@]}" GOENV=off GOWORK=off GOFLAGS=-mod=readonly go)
mkdir "$job"
mkdir "$job/home" "$job/src"

# Export the two tracked inputs without traversing omitted paths in a sparse checkout.
stage() {
    local dest=$job/src/sidecar/internal/upgradecheck/$fixture file=$kit/$fixture.txt
    export GIT_NO_LAZY_FETCH=1
    [[ $(git rev-parse --verify HEAD) == "$GITHUB_SHA" ]]
    git ls-files --error-unmatch "$kit/host.sh" >/dev/null
    git diff --quiet "$GITHUB_SHA" -- sidecar "$kit"
    git diff --cached --quiet "$GITHUB_SHA" -- sidecar "$kit"
    git ls-files --error-unmatch -z -- sidecar "$file" |
        git checkout-index --prefix="$job/src/" --ignore-skip-worktree-bits -z --stdin
    [[ -f $job/src/$file && ! -L $job/src/$file && ! -e $dest && ! -L $dest ]]
    cp "$job/src/$file" "$dest"
    cmp "$job/src/$file" "$dest"
    printf 'U6 source=%s tree=%s\n' "$GITHUB_SHA" "$(git rev-parse HEAD:sidecar)"
    sha256sum "$dest" "$kit/host.sh" | awk '{sub(/^.*\//, "", $2);print "U6", $2, $1}'
    cd "$job/src/sidecar"
    "${go_cli[@]}" version
}

markers() {
    local found=0
    grep -Eq 'SKIP|TODO|PENDING|"Action"[[:space:]]*:[[:space:]]*"skip"' "$@" || found=$?
    if (( found != 1 )); then
        echo "U6 skip or unfinished marker, or unreadable log" >&2
        return 1
    fi
}

compile() {
    local rc=0
    timeout -k 3 420 "${go_cli[@]}" test -c -trimpath -p 2 -cover -count=1 \
        -run "^$selected$" -o "$job/u6.test" ./internal/upgradecheck >"$job/build.log" 2>&1 || rc=$?
    markers "$job/build.log"
    if [[ $rc != 0 || ! -s $job/u6.test ]]; then
        echo "U6 compilation failed, status=$rc" >&2
        awk '/^[.a-z_\/]+[a-z_0-9]+\.go:[0-9]+:/{print "U6 build", $1;exit}' "$job/build.log"
        return 1
    fi
    sha256sum "$job/u6.test" | cut -d' ' -f1 >"$job/sha"
    printf 'U6 binary=%s\n' "$(<"$job/sha")"
}

check_files() {
    local -a query=(psql -XqAt -h "$1" -p 56078 -U postgres -d postgres -v ON_ERROR_STOP=1)
    local probe="SELECT count(*), count(*) FILTER (WHERE f.error IS NOT NULL),
        coalesce(string_agg(CASE WHEN f.name ~ '^[a-z_]+$' THEN f.name ELSE 'unknown' END
            || ':' || CASE WHEN f.error IS NULL THEN 'ignored'
                WHEN f.error = 'setting could not be applied' THEN 'unapplied'
                ELSE 'error' END || ':' || coalesce(s.source, 'unknown')
            || ':' || coalesce(s.context, 'unknown'), ',' ORDER BY f.seqno)
            FILTER (WHERE f.error IS NOT NULL OR NOT f.applied), 'none')
        FROM pg_catalog.pg_file_settings f
        LEFT JOIN pg_catalog.pg_settings s ON s.name=f.name"
    local observed
    observed=$("${query[@]}" -c "$probe")
    printf 'U6_FILE %s\n' "$observed"
    [[ $observed =~ ^[1-9][0-9]*\|0\| ]]
}

# This function is sent to bash inside the new container. Only the test binary uses stdin.
server() {
    set -euo pipefail
    umask 077
    local data=$HOME/data sock=/tmp/u6 bin=/tmp/u6.test rc=0
    local -a ctl=(pg_ctl -D "$data" -w -t 15)
    local -a query=(psql -XqAt -h "$sock" -p 56078 -U postgres -d postgres -v ON_ERROR_STOP=1)
    local sql="SELECT current_setting('server_version_num')::int / 10000,
        current_setting('listen_addresses'), current_setting('port'),
        setting, source, current_setting('data_directory'),
        (SELECT count(*) FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres')
        FROM pg_settings WHERE name = 'max_locks_per_transaction'"
    local dsn='postgres://postgres@/postgres?host=%2Ftmp%2Fu6&port=56078'
    [[ $(stat -f -c %T "$HOME" /tmp) == $'tmpfs\ntmpfs' ]]
    cat >"$bin"
    [[ $(sha256sum "$bin") == "$1  $bin" ]]
    chmod 500 "$bin"
    mkdir "$sock"
    initdb -D "$data" -E UTF8 --locale=C > /tmp/init.log 2>&1
    # The base image supplies a listener in the file. Match the empty startup value
    # in the new cluster as well, so it cannot cause an unrelated settings error.
    printf "\nlisten_addresses = ''\n" >>"$data/postgresql.conf"
    local flag='' source=default mode=default-64
    if [[ $3 == retained ]]; then
        flag='-c max_locks_per_transaction=64'
        source='command line'
        mode=explicit-64
    fi
    "${ctl[@]}" -l /tmp/pg.log -o "-h '' -k $sock -p 56078 $flag" start >/dev/null
    [[ -S $sock/.s.PGSQL.56078 ]]
    local expect="18||56078|64|$source|$data|0"
    [[ $("${query[@]}" -c "$sql") == "$expect" ]]
    local empty='SELECT count(*) FROM pg_catalog.pg_db_role_setting'
    if [[ $3 == cluster || $3 == carry ]]; then [[ $("${query[@]}" -c "$empty") == 0 ]]; fi
    check_files "$sock"
    echo "U6 ready $(postgres --version) socket-only $mode"
    SAGE_TEST_DATABASE_URL="$dsn&sslmode=disable&connect_timeout=3" \
        "$bin" -test.run="^$2$" -test.v=test2json -test.count=1 -test.parallel=1 \
        -test.timeout=45s -test.coverprofile=/tmp/cover.out || rc=$?
    [[ $rc == 0 || $rc == 1 ]]
    [[ -s /tmp/cover.out && $("${query[@]}" -c "$sql") == "$expect" ]]
    if [[ $3 == cluster || $3 == carry ]]; then [[ $("${query[@]}" -c "$empty") == 0 ]]; fi
    "${ctl[@]}" -m fast stop >/dev/null
    echo "U6 database cleaned and stopped"
    return "$rc"
}

docker_short() {
    timeout -k 1 4 "${docker_cli[@]}" "$@"
}

matching() {
    docker_short container ls -aq --no-trunc --filter "label=$label"
}

owned() {
    local fmt='{{.Id}} {{.Name}} {{.Image}} {{index .Config.Labels "astra.run"}}'
    local record
    [[ $1 =~ ^[0-9a-f]{64}$ ]] || return 1
    record=$(docker_short container inspect --format "$fmt" "$1") || return 1
    [[ $record == "$1 /$name $image $name" ]]
}

retire() {
    local id removed left
    id=$(matching) || return 1
    if [[ -s $job/cid ]]; then
        [[ $id == "$(<"$job/cid")" ]] || return 1
    fi
    if [[ -n $id ]]; then
        owned "$id" || return 1
        removed=$(docker_short container rm --force --volumes "$id") || return 1
        [[ $removed == "$id" ]] || return 1
    fi
    left=$(matching) || return 1
    [[ -z $left ]] || return 1
    printf 'U6 retired=%s remaining=0\n' "${id:-none}"
}

on_exit() {
    local rc=$?
    trap - EXIT
    trap '' INT TERM HUP
    if ! retire; then
        echo "U6 retirement unverified" >&2
        rc=2
    fi
    exit "$rc"
}

prepare() {
    local before volumes digest
    before=$(matching)
    [[ -z $before ]]
    timeout -k 3 120 "${docker_cli[@]}" pull "$base" >"$job/pull.log" 2>&1
    image=$(docker_short image inspect --format '{{.Id}}' "$base")
    [[ $image =~ ^sha256:[a-f0-9]{64}$ ]]
    volumes=$(docker_short image inspect --format '{{json .Config.Volumes}}' "$image")
    jq -e '.=={"/var/lib/postgresql":{}}' <<<"$volumes" >/dev/null
    digest=$(docker_short image inspect --format '{{index .RepoDigests 0}}' "$image")
    [[ $digest =~ ^(docker\.io/)?(library/)?postgres@sha256:[a-f0-9]{64}$ ]]
    printf 'U6 image=%s digest=%s\n' "$image" "$digest"
}

create() {
    local program id constraints mounts
    program=$(declare -f check_files server)
    program+=$'\nserver "$@"'
    trap on_exit EXIT
    trap 'exit 130' INT TERM HUP
    id=$(docker_short create --pull=never --name "$name" --label "$label" --cidfile "$job/cid" \
        --network none --read-only --interactive --init --log-driver none \
        --user postgres --workdir /var/lib/postgresql --pids-limit 128 --memory=1536m \
        --tmpfs /var/lib/postgresql:rw,size=768m,mode=1777 \
        --tmpfs /tmp:rw,exec,size=256m,mode=1777 \
        --entrypoint /usr/bin/env "$image" -i HOME=/var/lib/postgresql LC_ALL=C \
        PATH=/usr/lib/postgresql/18/bin:/usr/bin:/bin /bin/bash -ceu \
        "$program" u6 "$(<"$job/sha")" "$selected" "$profile")
    [[ $id == "$(<"$job/cid")" ]]
    owned "$id"
    constraints=$(docker_short container inspect --format '{{json .HostConfig}}' "$id")
    jq -e '.NetworkMode=="none" and .ReadonlyRootfs and (.PublishAllPorts|not)
        and (.Binds|length)==0 and (.PortBindings|length)==0
        and .Tmpfs=={"/var/lib/postgresql":"rw,size=768m,mode=1777",
                     "/tmp":"rw,exec,size=256m,mode=1777"}' <<<"$constraints" >/dev/null
    mounts=$(docker_short container inspect --format '{{json .Mounts}}' "$id")
    jq -e 'all(.[]; .Type=="tmpfs" and (.Destination=="/var/lib/postgresql"
        or .Destination=="/tmp"))' <<<"$mounts" >/dev/null
    printf 'U6 created=%s network=none tmpfs-only\n' "$id"
}

run_case() {
    local id state fmt
    id=$(<"$job/cid")
    owned "$id"
    fmt='{{.State.Status}} {{.State.ExitCode}} {{.State.OOMKilled}} {{.State.Dead}}'
    rc=0
    timeout -k 3 100 "${go_cli[@]}" tool test2json -t -p "$package" \
        bash -c 'exec docker --host "$1" start -ai "$2" <"$3"' u6 \
        "$socket" "$id" "$job/u6.test" >"$job/events.jsonl" 2>"$job/adapter.log" || rc=$?
    markers "$job/events.jsonl" "$job/adapter.log"
    jq -r '.Output // empty | split("U6_TRACE ") | select(length==2) | "U6_TRACE " + .[1]' \
        "$job/events.jsonl"
    echo "U6 process rc=$rc"
    state=$(docker_short container inspect --format "$fmt" "$id")
    [[ ( $rc == 0 || $rc == 1 ) && $state == "exited $rc false false" ]]
}

session_events() {
    jq -se --arg pkg "$package" --arg state "$1" '
      def cases: ["TestPG19MixedReportHistory","TestPG19MixedSettingEvidence",
                  "TestPG19SessionActionCount","TestPG19SessionScopeAdvice"];
      .[0].Action=="start" and .[0].Test==null and
      .[-1].Action==$state and .[-1].Test==null and
      all(.[]; .Package==$pkg and (.Test==null or (.Test as $t | cases | index($t)!=null))) and
      ([.[] | select(.Action=="run") | .Test] | sort) == cases and
      ([.[] | select(.Test!=null and (.Action=="pass" or .Action=="fail")) | .Test] | sort)
         == cases and
      ([.[] | select(.Action!="output")] | length)==10 and
      (any(.[]; .Test!=null and .Action=="fail") == ($state=="fail"))
    ' "$job/events.jsonl" >/dev/null
}

report() {
    local outcome=pass
    if [[ $rc == 1 ]]; then outcome=fail; fi
    local mode=default-64
    if [[ $profile == retained ]]; then mode=explicit-64; fi
    if [[ $profile == session ]]; then
        session_events "$outcome"
    else
        jq -se --arg t "$selected" --arg pkg "$package" --arg state "$outcome" '
          all(.[]; .Package==$pkg and (.Test==null or .Test==$t)) and
          ([.[] | select(.Action!="output") | [.Action,.Test]] ==
            [["start",null],["run",$t],[$state,$t],[$state,null]])
        ' "$job/events.jsonl" >/dev/null
    fi
    jq -jr '.Output // empty' "$job/events.jsonl" >"$job/text"
    markers "$job/text"
    grep -Ex 'U6 ready postgres \(PostgreSQL\) 18\.[0-9]+.* socket-only '"$mode" "$job/text"
    grep -Fx 'U6 database cleaned and stopped' "$job/text"
    grep -Ex 'coverage: [0-9]+(\.[0-9]+)?% of statements' "$job/text"
    sha256sum "$job/events.jsonl" | awk '{print "U6 events", $1}'
    sed 's/^/U6_EVENT /' "$job/events.jsonl"
    if [[ $rc == 1 && $profile == retained ]]; then
        local line
        line=$(grep -E '\.go:[0-9]+:' "$job/text" | grep -v 'U6_TRACE ')
        [[ $line != *$'\n'* && $line == *"$fixture:"* ]]
        [[ $line == *"the cleared default cannot confirm a restore blocker:"* ]]
        [[ $line == *"Status:block"* && $line == *"SQLState:57014"* ]]
        [[ $line == *"Could not check role and database defaults."* ]]
        [[ $line == *"object:current connection"* && $line == *"Total:2"* ]]
        echo "U6 RED cleared default classified block, SQLSTATE=57014, observations=2"
    fi
    printf 'U6 test=%s result=%s skipped=0\n' "$selected" "$outcome"
}

for step in stage compile prepare create run_case report; do
    printf 'U6 phase=%s\n' "$step"
    "$step"
done
exit "$rc"
