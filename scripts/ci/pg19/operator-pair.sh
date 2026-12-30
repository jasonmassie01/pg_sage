#!/usr/bin/env bash
# A hosted-only pair. The older server shares PG19's isolated loopback, never the host's.
set -euo pipefail
shopt -s inherit_errexit
[[ $# == 0 && ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${RUNNER_OS:-} == Linux && ${GITHUB_REPOSITORY:-} == jasonmassie01/pg_sage ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[0-9]+$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[0-9]+$ ]]
[[ ${PG_MAJOR:-} =~ ^1[4-9]$ && $PWD == "$GITHUB_WORKSPACE" && $RUNNER_TEMP == /* ]]
[[ $GITHUB_SHA =~ ^[a-f0-9]{40}$ && $(git rev-parse HEAD) == "$GITHUB_SHA" ]]
readonly run=astra-operator-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-$PG_MAJOR
readonly dir=$RUNNER_TEMP/$run kit=$PWD/scripts/ci/pg19 label=astra.run=$run
readonly older=$((PG_MAJOR == 19 ? 18 : PG_MAJOR))
readonly port19=$((PG_MAJOR == 19 ? 56041 : 56042))
readonly other=$((PG_MAJOR == 19 ? 56042 : 56041))
readonly pkg=github.com/pg-sage/sidecar/internal/api test=TestPG19OperatorReadback
readonly -a clean=(env -i HOME="$dir/home" PATH="$PATH" LC_ALL=C)
# Keep the isolated HOME while using the runner caches restored by setup-go.
readonly -a runnergo=(env -i HOME="$HOME" PATH="$PATH" GOENV=off GOWORK=off go)
build_cache=$("${runnergo[@]}" env GOCACHE)
module_cache=$("${runnergo[@]}" env GOMODCACHE)
[[ $HOME == /* && $build_cache == "$HOME/"* && $module_cache == "$HOME/"* ]]
readonly -a go=("${clean[@]}" GOENV=off GOWORK=off GOFLAGS=-mod=readonly
    GOCACHE="$build_cache" GOMODCACHE="$module_cache" go)
readonly -a docker=(docker --host unix:///var/run/docker.sock)
mkdir "$dir"
mkdir "$dir/home"

dock() {
    timeout -k 5 30 "${clean[@]}" "${docker[@]}" "$@"
}

guard() {
    local free
    [[ $GITHUB_ACTIONS == true && $RUNNER_ENVIRONMENT == github-hosted && $RUNNER_OS == Linux ]]
    free=$(df -Pk "$dir" / | awk 'NR>1 && (!n || $4<n) {n=$4} END {print n}')
    echo "PAIR_GUARD $1 PG$2 available_KiB=$free"
    [[ $free =~ ^[0-9]+$ && $free -ge 4194304 ]]
}

markers() {
    local rc=0
    grep -Eq 'SKIP|TODO|PENDING|"Action":"skip"' "$@" || rc=$?
    if (( rc != 1 )); then
        echo "PAIR_INVALID skip, pending work or unreadable test output" >&2
        return 1
    fi
}

compile() {
    local rc=0
    (
        cd sidecar || exit 2
        timeout -k 5 600 "${go[@]}" test -c -tags pg19pair -count=1 -cover -p 2 -trimpath \
            -o "$dir/operator.test" ./internal/api >"$dir/compile.log" 2>&1
    ) || rc=$?
    markers "$dir/compile.log"
    if (( rc )); then
        awk 'match($0,/[[:alnum:]_]+\.go:[0-9]+:[0-9]+/){ print substr($0,RSTART,RLENGTH) }' \
            "$dir/compile.log" | sed -n '1,10p'
        echo "PAIR_BUILD_FAILURE $rc" >&2
        return 1
    fi
}

build() {
    local pg=$1 ctx=$dir/$1 side=source sql=astra_patch--1.0.sql
    mkdir "$ctx"
    if (( pg == 19 )); then
        side=target
        sql=astra_patch--1.0--2.0.sql
        cp "$kit/Dockerfile" scripts/ci/images/{initdb-ci.sql,postgresql.ci.conf} "$ctx/"
        cp "$dir/operator.test" "$ctx/"
        printf '\nCOPY --chmod=0555 operator.test /opt/operator.test\n' >>"$ctx/Dockerfile"
    else
        printf 'FROM ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg%s-r2\n' "$pg" \
            >"$ctx/Dockerfile"
    fi
    cp "$kit/variants/$side/astra_patch.control" "$kit/variants/$side/$sql" "$ctx/"
    printf 'COPY --chmod=0444 astra_patch* /usr/share/postgresql/%s/extension/\n' "$pg" \
        >>"$ctx/Dockerfile"
    guard build "$pg"
    timeout -k 5 300 "${clean[@]}" "${docker[@]}" build --pull --load \
        --label "$label" --tag "$run-$pg" --iidfile "$ctx/image" "$ctx" >"$dir/$pg.build" 2>&1
    [[ $(<"$ctx/image") =~ ^sha256:[a-f0-9]{64}$ ]]
    echo "PAIR_IMAGE $pg $(<"$ctx/image")"
}

owned() {
    local pg=$1 id=$2 fmt
    fmt='{{.Name}} {{.Image}} {{index .Config.Labels "astra.run"}}'
    [[ $id =~ ^[a-f0-9]{64}$ && $id == "$(<"$dir/$pg/id")" ]] || return 1
    [[ $(dock container inspect -f "$fmt" "$id") == "/$run-$pg $(<"$dir/$pg/image") $run" ]]
}

retire() {
    local pg=$1 id left image
    left=$(dock container ls -aq --no-trunc --filter "label=$label" --filter "name=^/$run-$pg$")
    if [[ -n $left ]]; then
        id=$(<"$dir/$pg/id")
        [[ $left == "$id" ]]
        owned "$pg" "$id"
        dock container rm -fv "$id" >/dev/null
    fi
    if [[ -s $dir/$pg/image ]]; then
        image=$(<"$dir/$pg/image")
        [[ $image =~ ^sha256:[a-f0-9]{64}$ ]]
        [[ $(dock image inspect -f '{{index .Config.Labels "astra.run"}}' "$image") == "$run" ]]
        dock image rm --no-prune "$image" >/dev/null
    fi
}

cleanup() {
    local rc=$? pg left
    trap - EXIT
    trap '' INT TERM HUP
    set +e
    for pg in "$older" 19; do
        (set -e; retire "$pg")
        if (( $? )); then rc=2; fi
    done
    left=$(dock container ls -aq --filter "label=$label") || exit 2
    [[ -z $left ]] || exit 2
    left=$(dock image ls -aq --filter "label=$label") || exit 2
    [[ -z $left ]] || exit 2
    echo "PAIR_CLEAN $run status=$rc"
    exit "$rc"
}

launch() {
    local pg=$1 port=$2 network=$3 data=/var/lib/postgresql id
    if (( pg < 18 )); then data+=/data; fi
    guard create "$pg"
    id=$(dock create --rm --pull=never --name "$run-$pg" --label "$label" \
        --cidfile "$dir/$pg/id" --network "$network" --read-only --user postgres --init \
        --tmpfs "$data:rw,size=768m,mode=1777" --tmpfs /tmp:rw,size=128m,mode=1777 \
        --shm-size=256m --log-driver none -e PGPORT="$port" -e PGHOST=/tmp \
        --entrypoint /bin/bash "$(<"$dir/$pg/image")" -euc '
            initdb -D "$1/cluster" -U postgres -E UTF8 --locale=C >/tmp/init.log
            exec postgres -D "$1/cluster" -h 127.0.0.1 -k /tmp -p "$PGPORT"
        ' pair "$data")
    owned "$pg" "$id"
    dock container inspect "$id" | jq -e --arg data "$data" --arg net "$network" '
        .[0] | (.HostConfig | .NetworkMode==$net and .AutoRemove and .ReadonlyRootfs
            and (.Binds|length)==0 and (.PortBindings|length)==0 and (.PublishAllPorts|not)
            and .Tmpfs[$data]=="rw,size=768m,mode=1777" and (.Tmpfs|length)==2)
        and all(.Mounts[]; .Type=="tmpfs")' >/dev/null
    guard start "$pg"
    dock start "$id" >/dev/null
    for _ in {1..60}; do
        if dock exec "$id" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then
            verify "$id" "$pg" "$port" "$data"
            return
        fi
        sleep 1
    done
    echo "PAIR_START_FAILURE PG$pg" >&2
    return 1
}

verify() {
    local id=$1 pg=$2 port=$3 data=$4 vector=0.8.2 stamp sid got file want
    local -a psql=(psql -qAtX -v ON_ERROR_STOP=1 -U postgres -d postgres)
    if (( pg == 19 )); then vector=1.0.0; fi
    [[ $(dock exec "$id" stat -f -c %T "$data/cluster") == tmpfs ]]
    dock exec "$id" "${psql[@]}" -f /docker-entrypoint-initdb.d/10-ci.sql
    "${clean[@]}" bash scripts/ci/verify-test-postgres.sh "$id" "$pg"
    stamp=$(dock exec -i "$id" "${psql[@]}" -f - <"$kit/vector.sql")
    sid=${stamp##*|}
    [[ $sid =~ ^[0-9]{18,20}$ && $stamp == "$vector|$vector|off|$sid" ]]
    got=$(dock exec "$id" "${psql[@]}" -h 127.0.0.1 -p "$port" -c \
        "SELECT system_identifier,current_setting('listen_addresses') FROM pg_control_system()")
    [[ $got == "$sid|127.0.0.1" ]]
    for file in "$dir/$pg"/astra_patch*; do
        read -r want _ < <(sha256sum "$file")
        got=$(dock exec "$id" sha256sum "/usr/share/postgresql/$pg/extension/${file##*/}")
        [[ ${got%% *} == "$want" ]]
    done
    echo "$sid" >"$dir/$pg/system"
    echo "PAIR_MEMBER PG$pg port=$port vector=$vector cluster=$sid"
}

evidence() {
    local log=$dir/events.jsonl
    jq -rs --arg name "$test" '
        [.[] | select(.Test==$name and .Action=="output") | .Output] | join("")
        | split("\n") | map(select(contains("OPERATORREADBACK "))
        | split("OPERATORREADBACK ")[1] | fromjson)' "$log" >"$dir/phases.json"
    jq -r '.[] | ["PAIR_PHASE", .Primary, .PG, .Phase, .U2, .History, .Matched, .Complete,
        (.Errors|join(","))] | @tsv' "$dir/phases.json"
    jq -se --arg name "$test" --arg pkg "$pkg" '
        all(.[]; .Package==$pkg and .Action!="fail" and .Action!="skip")
        and ([.[] | select(.Action=="run") | .Test]==[$name])
        and ([.[] | select(.Action=="pass" and .Test) | .Test]==[$name])
        and (.[-1].Action=="pass" and (.[-1].Test|not))' "$log" >/dev/null
    jq -e --argjson major "$PG_MAJOR" --argjson pg "$older" \
        --arg src "$(<"$dir/$older/system")" --arg dst "$(<"$dir/19/system")" '
        map(.Phase)==["logical","repeat","blue_green","physical","wrong","recovered"]
        and all(.[]; .Primary==$major and .PG==$pg and .SourceID==$src and .PeerID==$dst
            and .Matched and .Complete and .Errors==[])' "$dir/phases.json" >/dev/null
}

run_test() {
    local id=$1 url=postgres://postgres@127.0.0.1 db=postgres?sslmode=disable rc=0
    [[ $(<"$dir/19/system") != "$(<"$dir/$older/system")" ]]
    guard test "$PG_MAJOR"
    timeout -k 5 300 "${go[@]}" tool test2json -t -p "$pkg" "${docker[@]}" exec "$id" \
        env -i HOME=/tmp PATH=/usr/bin:/bin PG_MAJOR="$PG_MAJOR" \
        SAGE_TEST_DATABASE_URL="$url:56041/$db" ASTRA_UPGRADE_PEER="$url:56042/$db" \
        /opt/operator.test -test.run="^$test$" -test.count=1 -test.timeout=4m \
        -test.v=test2json -test.coverprofile=/tmp/operator.cover \
        >"$dir/events.jsonl" 2>"$dir/stderr" || rc=$?
    markers "$dir/events.jsonl" "$dir/stderr"
    dock exec "$id" cat /tmp/operator.cover >"$dir/api.cover"
    [[ -s $dir/api.cover ]]
    (cd sidecar && "${go[@]}" tool cover -func="$dir/api.cover") |
        awk '/^total:/ {print "PAIR_COVER internal/api",$NF; seen=1} END {exit !seen}'
    evidence
    [[ $rc == 0 ]]
    echo "PAIR_PASS $PG_MAJOR $test"
}

guard compile "$PG_MAJOR"
compile
left=$(dock container ls -aq --filter "label=$label")
images=$(dock image ls -aq --filter "label=$label")
[[ -z $left && -z $images ]]
trap cleanup EXIT
trap 'exit 130' TERM INT HUP
build 19
build "$older"
launch 19 "$port19" none
pg19=$(<"$dir/19/id")
launch "$older" "$other" "container:$pg19"
run_test "$pg19"
