#!/usr/bin/env bash
# One observer binary, fresh isolated servers. All connections use private sockets.
set -euo pipefail
shopt -s inherit_errexit
umask 077
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${RUNNER_OS:-} == Linux && ${GITHUB_EVENT_NAME:-} == push && $# == 0 ]]
[[ ${GITHUB_REPOSITORY:-} == jasonmassie01/pg_sage && $PWD == "$GITHUB_WORKSPACE" ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-registration-c2 ]]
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

markers() {
    local result=0
    grep -Eq 'SKIP|TODO|PENDING|"Action":"skip"' "$@" || result=$?
    [[ $result == 1 ]]
}

observer() {
    [[ $(git rev-parse HEAD) == "$GITHUB_SHA" && $(git rev-parse HEAD:sidecar) == "$tree" ]]
    [[ -z $(git status --porcelain --untracked-files=all) ]]
    printf 'DRILL_PIN %s %s\n' "$GITHUB_SHA" "$tree"
    cd sidecar
    "${tool[@]}" version
    compile api ./internal/api
    compile cmd ./cmd/pg_sage_sidecar
    cd "$GITHUB_WORKSPACE"
}

compile() {
    local pkg=$1 target=$2 rc=0 log=$job/$1.log
    timeout -k 5 600 "${tool[@]}" test -c -count=1 -cover -trimpath -p 2 \
        -o "$job/build/$pkg.test" "$target" >"$log" 2>&1 || rc=$?
    markers "$log"
    if (( rc )); then
        awk '/[a-z_]+.go:[0-9]+:/ {print "DRILL_BUILD", substr($0,1,145)}' "$log" |
            sed -n '1,8p'
        echo "DRILL_BUILD_FAILURE $rc"
        return 1
    fi
}

build() {
    cp "$kit/server.sh" "$kit/copy.sh" "$job/build/"
    printf 'FROM pgvector/pgvector:pg19@sha256:%s\n' "$digest" >"$job/build/Dockerfile"
    cat >>"$job/build/Dockerfile" <<'RECIPE'
COPY --chmod=0555 cmd.test api.test server.sh copy.sh /opt/drills/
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
    id=$(dock create --pull=never --name "$name" --label "$label" --cidfile "$job/$pg-$pkg.cid" \
        --network none --read-only --init --log-driver none --pids-limit 128 --memory=3072m \
        --tmpfs /var/lib/postgresql:rw,size=2048m,mode=1777 \
        --tmpfs /tmp:rw,size=512m,mode=1777 \
        --entrypoint /usr/bin/env "$image" -i HOME=/var/lib/postgresql LC_ALL=C \
        PATH="/usr/lib/postgresql/$pg/bin:/usr/bin:/bin" \
        /bin/bash /opt/drills/server.sh "$pg" "$binary" "$pkg")
    [[ $id == "$(<"$job/$pg-$pkg.cid")" && $(containers) == "$id" ]]
    owned "$id"
    config=$(dock container inspect --format '{{json .HostConfig}}' "$id")
    jq -e '.NetworkMode=="none" and .ReadonlyRootfs and (.PublishAllPorts|not)
        and (.Binds|length)==0 and (.PortBindings|length)==0
        and .Tmpfs=={"/var/lib/postgresql":"rw,size=2048m,mode=1777",
                     "/tmp":"rw,size=512m,mode=1777"}' <<<"$config" >/dev/null
    mounts=$(dock container inspect --format '{{json .Mounts}}' "$id")
    jq -e 'all(.[]; .Type=="tmpfs" and (.Destination=="/var/lib/postgresql"
        or .Destination=="/tmp"))' <<<"$mounts" >/dev/null
    echo "DRILL_CREATED $pg $id"
}

observe() {
    local out=$job/$pg-$pkg.jsonl rc=0 fmt state
    timeout -k 4 250 "${tool[@]}" tool test2json -t \
        -p "github.com/pg-sage/sidecar/$package" \
        docker --host unix:///var/run/docker.sock start -a "$id" \
        >"$out" 2>"$job/$pg.stderr" || rc=$?
    markers "$out" "$job/$pg.stderr"
    fmt='{{.State.Status}} {{.State.ExitCode}} {{.State.OOMKilled}} {{.State.Dead}}'
    state=$(dock container inspect --format "$fmt" "$id")
    echo "DRILL_EXIT $pg $rc $state"
    [[ ( $rc == 0 || $rc == 1 ) && $state == "exited $rc false false" ]]
    retire "$id"
    python3 -B -S "$kit/record.py" "$pg" "$binary" "$out" "$rc" "$pkg" || status=1
}

[[ -z $(containers) && -z $(dock image ls -aq --no-trunc --filter "label=$label") ]]
trap on_exit EXIT
trap 'exit 130' INT TERM HUP
observer
build
status=0
for pg in 19; do
    for pkg in api cmd; do
        package=internal/api
        if [[ $pkg == cmd ]]; then package=cmd/pg_sage_sidecar; fi
        read -r binary _ < <(sha256sum "$job/build/$pkg.test")
        [[ $binary =~ ^[0-9a-f]{64}$ ]]
        echo "DRILL_BINARY $pg $pkg $binary"
        create
        observe
    done
done
echo "DRILL_DONE $GITHUB_SHA"
exit "$status"
