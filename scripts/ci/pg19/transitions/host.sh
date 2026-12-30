#!/usr/bin/env bash
# One observer binary, six fresh servers. All connections use private sockets.
set -euo pipefail
shopt -s inherit_errexit
umask 077
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${RUNNER_OS:-} == Linux && ${GITHUB_EVENT_NAME:-} == push && $# == 0 ]]
[[ ${GITHUB_REPOSITORY:-} == jasonmassie01/pg_sage && $PWD == "$GITHUB_WORKSPACE" ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-live-schema-c2 ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[1-9][0-9]{0,19}$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[1-9][0-9]{0,4}$ ]]
[[ ${GITHUB_SHA:-} =~ ^[0-9a-f]{40}$ && ${RUNNER_TEMP:-} == /* && -d $RUNNER_TEMP ]]
readonly run=astra-constraints-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT
readonly job=$RUNNER_TEMP/$run kit=$PWD/scripts/ci/pg19/transitions
readonly tree=bcf9419abeda589728429fda7ce3f9fca6a532c7
readonly digest=982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837
readonly label=astra.run=$run
readonly -a isolated=(env -i PATH="$PATH" HOME="$job/home" LC_ALL=C)
readonly -a localdocker=("${isolated[@]}" docker --host unix:///var/run/docker.sock)
readonly -a tool=("${isolated[@]}" GOENV=off GOWORK=off GOFLAGS=-mod=readonly go)
check_disk() {
    local free
    free=$(df -Pk "$RUNNER_TEMP" | awk 'NR==2 {print $4}')
    [[ $free =~ ^[0-9]+$ && $free -ge 20971520 ]]
    printf 'AVAILABLE_KIB %s %s\n' "$1" "$free"
}

check_disk start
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
    local f dest result=0
    [[ $(git rev-parse HEAD) == "$GITHUB_SHA" && $(git rev-parse HEAD:sidecar) == "$tree" ]]
    [[ -z $(git status --porcelain --untracked-files=all) ]]
    printf 'GRAMMAR_PIN %s %s\n' "$GITHUB_SHA" "$tree"
    cd sidecar
    for f in "$kit"/grammar_*_test.go.txt; do
        dest=internal/migration/${f##*/}
        dest=${dest%.txt}
        [[ ! -e $dest && -f $f && ! -L $f ]]
        cp "$f" "$dest"
        cmp "$f" "$dest"
        sha256sum "$dest" | awk '{print "GRAMMAR_INPUT", $1, $2}'
    done
    "${tool[@]}" version
    timeout -k 5 480 "${tool[@]}" test -c -count=1 -cover -trimpath -p 2 \
        -o "$job/build/read.test" ./internal/migration >"$job/go.log" 2>&1 || result=$?
    markers "$job/go.log"
    if (( result )); then
        awk '/grammar_[a-z_]+_test.go:[0-9]+:/ {print substr($0,1,165)}' "$job/go.log" |
            sed -n '1,8p'
        return 1
    fi
    read -r binary _ < <(sha256sum "$job/build/read.test")
    [[ $binary =~ ^[0-9a-f]{64}$ ]]
    echo "GRAMMAR_BINARY $binary"
    cd "$GITHUB_WORKSPACE"
}

build() {
    check_disk build
    cp "$kit/server.sh" "$job/build/"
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
COPY --chmod=0555 read.test server.sh /opt/grammar/
USER postgres
WORKDIR /var/lib/postgresql
RECIPE
    timeout -k 5 280 "${localdocker[@]}" build --pull --load --no-cache \
        --label "$label" --iidfile "$job/iid" "$job/build" >"$job/build.log" 2>&1
    image=$(<"$job/iid")
    [[ $image =~ ^sha256:[0-9a-f]{64}$ ]]
    [[ $(dock image ls -aq --no-trunc --filter "label=$label") == "$image" ]]
    echo "GRAMMAR_IMAGE $image"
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
    echo "GRAMMAR_REMOVED $pg $id"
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
        echo "GRAMMAR_RETIRED $own"
    fi
    exit "$rc"
}

create() {
    local config mounts
    check_disk "server-$pg"
    name=$run-$pg
    since=$(date +%s)
    id=$(dock create --rm --pull=never --name "$name" --label "$label" --cidfile "$job/$pg.cid" \
        --network none --read-only --init --log-driver none --pids-limit 128 --memory=1536m \
        --tmpfs /var/lib/postgresql:rw,size=768m,mode=1777 \
        --tmpfs /tmp:rw,size=128m,mode=1777 \
        --entrypoint /usr/bin/env "$image" -i HOME=/var/lib/postgresql LC_ALL=C \
        PATH="/usr/lib/postgresql/$pg/bin:/usr/bin:/bin" \
        /bin/bash /opt/grammar/server.sh "$pg" "$binary")
    [[ $id == "$(<"$job/$pg.cid")" && $(containers) == "$id" ]]
    owned "$id"
    config=$(dock container inspect --format '{{json .HostConfig}}' "$id")
    jq -e '.AutoRemove and .NetworkMode=="none" and .ReadonlyRootfs and (.PublishAllPorts|not)
        and (.Binds|length)==0 and (.PortBindings|length)==0
        and .Tmpfs=={"/var/lib/postgresql":"rw,size=768m,mode=1777",
                     "/tmp":"rw,size=128m,mode=1777"}' <<<"$config" >/dev/null
    mounts=$(dock container inspect --format '{{json .Mounts}}' "$id")
    jq -e 'all(.[]; .Type=="tmpfs" and (.Destination=="/var/lib/postgresql"
        or .Destination=="/tmp"))' <<<"$mounts" >/dev/null
    echo "GRAMMAR_CREATED $pg $id"
}

observe() {
    local out=$job/$pg.jsonl rc=0 events
    timeout -k 4 190 "${tool[@]}" tool test2json -t \
        -p github.com/pg-sage/sidecar/internal/migration \
        docker --host unix:///var/run/docker.sock start -a "$id" \
        >"$out" 2>"$job/$pg.stderr" || rc=$?
    markers "$out" "$job/$pg.stderr"
    [[ $rc == 0 || $rc == 1 ]]
    events=$(dock events --since "$since" --until "$(($(date +%s) + 1))" \
        --filter type=container --filter "container=$id" --format '{{json .}}')
    jq -es --arg id "$id" --arg rc "$rc" '
      all(.[]; .Actor.ID==$id) and
      ([.[]|select(.Action=="die")|.Actor.Attributes.exitCode]==[$rc]) and
      ([.[]|select(.Action=="oom")]|length==0) and
      ([.[]|select(.Action=="destroy")]|length==1)
    ' <<<"$events" >/dev/null
    [[ -z $(containers) ]]
    echo "GRAMMAR_DIE $pg $rc oom=0 destroy=1"
    echo "GRAMMAR_REMOVED $pg $id"
    python3 -B -S "$kit/record.py" "$pg" "$binary" "$out" "$rc"
}

[[ -z $(containers) && -z $(dock image ls -aq --no-trunc --filter "label=$label") ]]
trap on_exit EXIT
trap 'exit 130' INT TERM HUP
observer
build
for pg in 19 18 14 17 15 16; do
    create
    observe
done
echo "GRAMMAR_DONE $GITHUB_SHA"
