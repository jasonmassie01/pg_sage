#!/usr/bin/env bash
# One observer binary, fresh isolated servers. All connections use private sockets.
set -euo pipefail
shopt -s inherit_errexit
umask 077
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${RUNNER_OS:-} == Linux && ${GITHUB_EVENT_NAME:-} == push && $# == 0 ]]
[[ ${GITHUB_REPOSITORY:-} == jasonmassie01/pg_sage && $PWD == "$GITHUB_WORKSPACE" ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-drills-c2 ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[1-9][0-9]{0,19}$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[1-9][0-9]{0,4}$ ]]
[[ ${GITHUB_SHA:-} =~ ^[0-9a-f]{40}$ && ${RUNNER_TEMP:-} == /* && -d $RUNNER_TEMP ]]
readonly run=astra-drills-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT
readonly job=$RUNNER_TEMP/$run kit=$PWD/scripts/ci/pg19/drills
readonly tree=$(git rev-parse HEAD:sidecar)
readonly digest=982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837
readonly label=astra.run=$run
readonly -a isolated=(env -i PATH="$PATH" HOME="$job/home" LC_ALL=C)
readonly -a localdocker=("${isolated[@]}" docker --host unix:///var/run/docker.sock)
readonly -a tool=("${isolated[@]}" GOENV=off GOWORK=off GOFLAGS=-mod=readonly go)
mkdir "$job"
mkdir "$job/home" "$job/build"

dock() {
    timeout -k 2 8 "${localdocker[@]}" "$@"
}

host_space() {
    local free home
    free=$(df -B1 --output=avail "$job" | tail -1 | tr -d ' ')
    home=$(du -sb "$job/home" | cut -f1)
    echo "DRILL_BUDGET $1 $free $home"
    [[ $free =~ ^[0-9]+$ && $home =~ ^[0-9]+$ ]]
    (( free >= 3000000000 && home < 15000000000 ))
}

removed() {
    local remaining
    remaining=$(containers)
    if [[ -n $remaining ]]; then
        [[ $remaining == "$id" ]]
        # The attached client can exit just before the engine finishes auto-removal.
        sleep 1
        remaining=$(containers)
    fi
    [[ -z $remaining ]]
    echo "DRILL_REMOVED $pg $id"
}

markers() {
    local result=0
    grep -Eq 'SKIP|TODO|PENDING|"Action":"skip"' "$@" || result=$?
    [[ $result == 1 ]]
}

observer() {
    local f dest result=0
    [[ $(git rev-parse HEAD) == "$GITHUB_SHA" && $(git rev-parse HEAD:sidecar) == "$tree" ]]
    [[ -z $(git status --porcelain --untracked-files=all) ]]
    printf 'DRILL_PIN %s %s\n' "$GITHUB_SHA" "$tree"
    cd sidecar
    for f in "$kit"/physical_*_test.go.txt; do
        dest=internal/drill/${f##*/}
        dest=${dest%.txt}
        [[ ! -e $dest && -f $f && ! -L $f ]]
        cp "$f" "$dest"
        cmp "$f" "$dest"
        sha256sum "$dest" | awk '{print "DRILL_INPUT", $1, $2}'
    done
    path_observer scheduled_path_test.go cmd/pg_sage_sidecar
    path_observer reported_path_test.go internal/api
    "${tool[@]}" version
    timeout -k 5 480 "${tool[@]}" test -c -count=1 -cover -trimpath -p 2 \
        -o "$job/build/read.test" ./internal/drill >"$job/go.log" 2>&1 || result=$?
    markers "$job/go.log"
    if (( result )); then
        awk '/[a-z_]+.go:[0-9]+:/ {print substr($0,1,165)}' "$job/go.log" |
            sed -n '1,8p'
        echo "DRILL_BUILD_FAILURE $result"
        return 1
    fi
    compile_api
    compile_schedule
    cd "$GITHUB_WORKSPACE"
}

compile_schedule() {
    local rc=0
    timeout -k 5 420 "${tool[@]}" test -c -count=1 -cover -trimpath -p 2 \
        -o "$job/build/schedule.test" ./cmd/pg_sage_sidecar >"$job/schedule.log" 2>&1 || rc=$?
    markers "$job/schedule.log"
    if (( rc )); then
        awk '/[a-z_]+.go:[0-9]+:/ {print "DRILL_SCHEDULE_BUILD", substr($0,1,155)}' \
            "$job/schedule.log" | sed -n '1,8p'
        return 1
    fi
}

compile_api() {
    local rc=0
    timeout -k 5 420 "${tool[@]}" test -c -count=1 -cover -trimpath -p 2 \
        -o "$job/build/api.test" ./internal/api >"$job/api.log" 2>&1 || rc=$?
    markers "$job/api.log"
    if (( rc )); then
        awk '/[a-z_]+.go:[0-9]+:/ {print "DRILL_API_BUILD", substr($0,1,155)}' \
            "$job/api.log" | sed -n '1,8p'
        return 1
    fi
    timeout -k 5 270 "${tool[@]}" build -trimpath -p 2 -o "$job/sidecar" \
        ./cmd/pg_sage_sidecar >"$job/main.log" 2>&1 || rc=$?
    if (( rc )); then
        awk '/[a-z_]+.go:[0-9]+:/ {print "DRILL_MAIN_BUILD", substr($0,1,154)}' \
            "$job/main.log" | sed -n '1,8p'
        return 1
    fi
    sha256sum "$job/sidecar" | awk '{print "DRILL_PROGRAM", $1}'
}

build() {
    cp "$kit/server.sh" "$kit/copy.sh" "$kit/serve-path.sh" "$job/build/"
    printf 'FROM pgvector/pgvector:pg19@sha256:%s\n' "$digest" >"$job/build/Dockerfile"
    cat >>"$job/build/Dockerfile" <<'RECIPE'
RUN set -eu; \
    echo 'create_main_cluster = false' >> /etc/postgresql-common/createcluster.conf; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
        postgresql-14 postgresql-15 postgresql-16 postgresql-17 postgresql-18; \
    for pg in 14 15 16 17 18 19; do \
        test -x "/usr/lib/postgresql/$pg/bin/pg_ctl"; \
        "/usr/lib/postgresql/$pg/bin/postgres" --version; \
    done
COPY --chmod=0555 read.test api.test schedule.test /opt/drills/
COPY --chmod=0555 server.sh copy.sh serve-path.sh /opt/drills/
USER postgres
WORKDIR /var/lib/postgresql
RECIPE
    timeout -k 5 280 "${localdocker[@]}" build --pull --load --no-cache \
        --label "$label" --iidfile "$job/iid" "$job/build" >"$job/build.log" 2>&1
    image=$(<"$job/iid")
    [[ $image =~ ^sha256:[0-9a-f]{64}$ ]]
    [[ $(dock image ls -aq --no-trunc --filter "label=$label") == "$image" ]]
    echo "DRILL_IMAGE $image"
}

containers() {
    dock container ls -aq --no-trunc --filter "label=$label"
}

owned() {
    local fmt seen
    [[ $1 =~ ^[0-9a-f]{64}$ ]] || return 1
    fmt='{{.Id}} {{.Image}} {{.Name}} {{index .Config.Labels "astra.run"}}'
    seen=$(dock container inspect --format "$fmt" "$1") || return 1
    [[ $seen == "$1 $image /$name $run" ]]
}

retire() {
    local id=$1 gone
    owned "$id" || return 1
    gone=$(dock container rm --force --volumes "$id") || return 1
    [[ $gone == "$id" ]] || return 1
    gone=$(containers) || return 1
    [[ -z $gone ]] || return 1
    echo "DRILL_REMOVED $pg $id"
}

on_exit() {
    local rc=$? remaining own
    trap - EXIT
    trap '' INT TERM HUP
    remaining=$(containers) || exit 2
    if [[ -n $remaining ]]; then
        retire "$remaining" || exit 2
        rc=2
    fi
    own=$(dock image ls -aq --no-trunc --filter "label=$label") || exit 2
    if [[ -n $own ]]; then
        [[ $own == "${image:-}" && $own =~ ^sha256:[0-9a-f]{64}$ ]] || exit 2
        dock image rm --no-prune "$own" >/dev/null || exit 2
        remaining=$(dock image ls -aq --no-trunc --filter "label=$label") || exit 2
        [[ -z $remaining ]] || exit 2
        echo "DRILL_RETIRED $own"
    fi
    exit "$rc"
}

create() {
    local config mounts
    name=$run-$pg-$pkg
    id=$(dock create --rm --pull=never --name "$name" --label "$label" \
        --cidfile "$job/$pg-$pkg.cid" \
        --network none --read-only --init --log-driver none --pids-limit 128 --memory=3072m \
        --tmpfs /var/lib/postgresql:rw,size=2048m,mode=1777 \
        --tmpfs /tmp:rw,size=512m,mode=1777 \
        --entrypoint /usr/bin/env "$image" -i HOME=/var/lib/postgresql LC_ALL=C \
        PATH="/usr/lib/postgresql/$pg/bin:/usr/bin:/bin" \
        /bin/bash /opt/drills/server.sh "$pg" "$binary" "$pkg")
    [[ $id == "$(<"$job/$pg-$pkg.cid")" && $(containers) == "$id" ]]
    owned "$id"
    config=$(dock container inspect --format '{{json .HostConfig}}' "$id")
    jq -e '.NetworkMode=="none" and .ReadonlyRootfs and .AutoRemove
        and (.PublishAllPorts|not)
        and (.Binds|length)==0 and (.PortBindings|length)==0
        and .Tmpfs=={"/var/lib/postgresql":"rw,size=2048m,mode=1777",
                     "/tmp":"rw,size=512m,mode=1777"}' <<<"$config" >/dev/null
    mounts=$(dock container inspect --format '{{json .Mounts}}' "$id")
    jq -e 'all(.[]; .Type=="tmpfs" and (.Destination=="/var/lib/postgresql"
        or .Destination=="/tmp"))' <<<"$mounts" >/dev/null
    echo "DRILL_CREATED $pg $id"
}

observe() {
    local out=$job/$pg-$pkg.jsonl rc=0
    host_space "$pg-$pkg"
    timeout -k 4 250 "${tool[@]}" tool test2json -t \
        -p "github.com/pg-sage/sidecar/$package" \
        docker --host unix:///var/run/docker.sock start -a "$id" \
        >"$out" 2>"$job/$pg.stderr" || rc=$?
    markers "$out" "$job/$pg.stderr"
    echo "DRILL_EXIT $pg $rc"
    [[ $rc == 0 || $rc == 1 ]]
    removed
    # Keep every ordinary failure. Isolation, cleanup and marker errors remain fatal.
    python3 -B -S "$kit/record.py" "$pg" "$binary" "$out" "$rc" "$pkg" || status=1
}

path_observer() {
    local src=$kit/$1.txt target=$2/$1
    [[ -f $src && ! -L $src && ! -e $target ]]
    cp -- "$src" "$target"
    cmp "$src" "$target"
    sha256sum "$target" | awk '{print "DRILL_INPUT", $1, $2}'
}

check_path() {
    local capture=$job/path.stdout rc=0
    pg=19
    pkg=path
    binary=$(cd "$job/build" && sha256sum schedule.test api.test serve-path.sh |
        sha256sum | cut -d ' ' -f 1)
    [[ $binary =~ ^[a-f0-9]{64}$ && ! -e $capture ]]
    echo "DRILL_BINARY $pg $pkg $binary"
    create
    host_space report
    timeout -k 4 240 "${localdocker[@]}" start -a "$id" \
        >"$capture" 2>"$job/path.stderr" || rc=$?
    markers "$capture" "$job/path.stderr"
    echo "DRILL_PATH_EXIT $rc"
    removed
    if (( rc != 0 )); then
        grep -E '^DRILL_(PATH_(FAIL|CHECK)|SETUP_FAIL|SCHEDULED|PATH_PASS|COVER) ' \
            "$capture" "$job/path.stderr" | cut -c1-212 | sed -E 's/^[^:]*://'
        return 1
    fi
    grep -E '^DRILL_(SCHEDULED|PATH_PASS|COVER|OPEN|STOP) ' "$capture"
    sha256sum "$capture" | awk '{print "DRILL_PATH_CAPTURE", $1}'
    render_report "$capture"
}

render_report() {
    local rc=0 out=$job/page.json log=$job/page.log
    cd sidecar/web
    path_observer HostedReportPath.test.jsx src/components
    timeout -k 5 150 "${isolated[@]}" npm ci --no-fund --no-audit >"$log" 2>&1
    timeout -k 5 105 "${isolated[@]}" ASTRA_DRILL_CAPTURE="$1" \
        ./node_modules/.bin/vitest run src/components/HostedReportPath.test.jsx \
        --reporter=json --outputFile="$out" --maxWorkers=1 --minWorkers=1 >>"$log" 2>&1 || rc=$?
    if [[ ! -s $out ]]; then
        echo "DRILL_WEB_ABORT $rc"
        return 1
    fi
    jq -er '.testResults[].assertionResults[] |
        "DRILL_WEB " + .status + " " + .fullName' "$out"
    jq -er '.testResults[].assertionResults[] | select(.status=="failed") |
        .failureMessages[] | split("\n") | .[0:3][] | "DRILL_WEB_ERROR " + .[0:110]' \
        "$out" || [[ $rc == 0 ]]
    jq -e '.numPendingTests==0 and .numTodoTests==0 and
        .numTotalTests==2 and .numPassedTests==2' "$out" >/dev/null
    [[ $rc == 0 ]]
    cd "$GITHUB_WORKSPACE"
}

[[ -z $(containers) && -z $(dock image ls -aq --no-trunc --filter "label=$label") ]]
trap on_exit EXIT
trap 'exit 130' INT TERM HUP
host_space compile
observer
host_space build
build
status=0
for pg in 19 18 17 14 15 16; do
    for pkg in drill api cmd; do
        case "$pkg" in
            drill) exe=read; package=internal/drill ;;
            api) exe=api; package=internal/api ;;
            cmd) exe=schedule; package=cmd/pg_sage_sidecar ;;
        esac
        read -r binary _ < <(sha256sum "$job/build/$exe.test")
        [[ $binary =~ ^[0-9a-f]{64}$ ]]
        echo "DRILL_BINARY $pg $pkg $binary"
        create
        observe
    done
done
echo "DRILL_MATRIX_DONE $GITHUB_SHA $status"
check_path
echo "DRILL_DONE $GITHUB_SHA"
exit "$status"
