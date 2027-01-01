#!/usr/bin/env bash
# One hosted profile per ephemeral runner, one disposable database cluster per major.
set -euo pipefail
shopt -s inherit_errexit
umask 077
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${RUNNER_OS:-} == Linux && ${GITHUB_EVENT_NAME:-} == push && $# == 1 ]]
[[ ${GITHUB_REPOSITORY:-} == jasonmassie01/pg_sage && $PWD == "$GITHUB_WORKSPACE" ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/advice-timed-drills-1231 ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[1-9][0-9]{0,19}$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[1-9][0-9]{0,4}$ ]]
[[ ${GITHUB_SHA:-} =~ ^[0-9a-f]{40}$ && ${RUNNER_TEMP:-} == /* && -d $RUNNER_TEMP ]]
[[ $1 == candidate || $1 == baseline ]]
readonly profile=$1 run=astra-g8-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-$1
readonly kit=$PWD/proof/scripts/ci/pg19/g8 job=$RUNNER_TEMP/$run label=astra.run=$run
readonly baseline=956ad67325442f3e8d7f98cd8a4fb750517a5dbe
readonly base=982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837
readonly helper=b10a4ba87375aace40f3b57f87bca377b5f9af3f30ae0c34f3f64c48847c64d4
readonly -a clean=(env -i PATH="$PATH" HOME="$job/home" LC_ALL=C)
readonly -a docker=(docker --host unix:///var/run/docker.sock)
readonly -a go=("${clean[@]}" GOENV=off GOWORK=off GOFLAGS=-mod=readonly go)
readonly -a judge=("${clean[@]}" python3 -B -S "$kit/g8.py")
mkdir "$job"
mkdir "$job/home" "$job/src" "$job/build" "$job/build/g8-cases"

dock() {
    timeout -k 2 12 "${clean[@]}" "${docker[@]}" "$@"
}

markers() {
    local result=0
    grep -Eq 'SKIP|TODO|PENDING|"Action":"skip"' "$@" || result=$?
    [[ $result == 1 ]]
}

stage() {
    local pin tree repo=proof head changes
    pin=$(<"$kit/candidate.sha")
    [[ $pin =~ ^[0-9a-f]{40}$ && $pin != "$baseline" ]]
    [[ $(git -C proof rev-parse HEAD) == "$GITHUB_SHA" ]]
    [[ $(git -C proof rev-parse HEAD^) == "$pin" ]]
    [[ $(git -C proof rev-parse HEAD:sidecar) == "$(git -C proof rev-parse "$pin:sidecar")" ]]
    changes=$(git -C proof status --porcelain --untracked-files=all)
    [[ -z $changes ]]
    [[ $(sha256sum "$kit/copy.sh") == "$helper  $kit/copy.sh" ]]
    [[ $(cut -d' ' -f1 "$kit/g8-cases/draw") == "$pin" ]]
    head=$pin
    if [[ $profile == baseline ]]; then
        repo=release
        head=$baseline
        [[ $(git -C release rev-parse HEAD) == "$baseline" ]]
        changes=$(git -C release status --porcelain --untracked-files=all)
        [[ -z $changes ]]
    fi
    tree=$(git -C "$repo" rev-parse "$head:sidecar")
    [[ $tree =~ ^[0-9a-f]{40}$ ]]
    git -C "$repo" archive --format=tar "$head:sidecar" | tar -C "$job/src" -xf -
    diff -qr --no-dereference "$job/src" "$repo/sidecar" >/dev/null
    echo "G8_PIN $profile $GITHUB_SHA $pin $head $tree"
}

compile() {
    local f dest rc=0
    local -a files=(g8_judge_test.go)
    if [[ $profile == candidate ]]; then files+=(g8_prediction_test.go); fi
    for f in "${files[@]}"; do
        dest=$job/src/internal/drill/$f
        [[ ! -e $dest && ! -L $dest && -f $kit/$f.txt && ! -L $kit/$f.txt ]]
        cp "$kit/$f.txt" "$dest"
        cmp "$kit/$f.txt" "$dest"
        sha256sum "$dest" | awk -v f="$f" '{print "G8_INPUT", f, $1}'
    done
    (
        cd "$job/src" || exit 2
        "${go[@]}" version
        timeout -k 5 480 "${go[@]}" test -c -cover -count=1 -p 2 -trimpath \
            -o "$job/build/read.test" ./internal/drill >"$job/compile.log" 2>&1
    ) || rc=$?
    markers "$job/compile.log"
    if (( rc )); then echo "G8_BUILD_FAILURE $profile $rc"; return 2; fi
    read -r binary _ < <(sha256sum "$job/build/read.test")
    [[ $binary =~ ^[a-f0-9]{64}$ ]]
    echo "G8_BINARY $profile $binary"
}

build() {
    cp "$kit/copy.sh" "$kit/g8.sh" "$job/build/"
    cp "$kit"/g8-cases/{14..19} "$job/build/g8-cases/"
    printf 'FROM pgvector/pgvector:pg19@sha256:%s\n' "$base" >"$job/build/Dockerfile"
    cat >>"$job/build/Dockerfile" <<'RECIPE'
RUN set -eu; \
    echo 'create_main_cluster = false' >> /etc/postgresql-common/createcluster.conf; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
        postgresql-14 postgresql-15 postgresql-16 postgresql-17 postgresql-18; \
    for pg in 14 15 16 17 18 19; do test -x "/usr/lib/postgresql/$pg/bin/pg_ctl"; done
COPY --chmod=0555 read.test g8.sh copy.sh /opt/drills/
COPY --chmod=0555 g8-cases/ /opt/drills/g8-cases/
USER postgres
WORKDIR /var/lib/postgresql
RECIPE
    timeout -k 5 280 "${clean[@]}" "${docker[@]}" build --pull --load --no-cache \
        --tag "$run" --label "$label" --iidfile "$job/iid" "$job/build" \
        >"$job/build.log" 2>&1
    image=$(<"$job/iid")
    [[ $image =~ ^sha256:[0-9a-f]{64}$ && $(images) == "$image" ]]
    echo "G8_IMAGE $profile $image"
}

containers() {
    dock container ls -aq --no-trunc --filter "label=$label"
}

images() {
    dock image ls -aq --no-trunc --filter "label=$label"
}

owned() {
    local fmt seen
    [[ $1 =~ ^[0-9a-f]{64}$ && $1 == "$(<"$job/$pg.cid")" ]] || return 1
    fmt='{{.Id}} {{.Image}} {{.Name}} {{index .Config.Labels "astra.run"}}'
    seen=$(dock container inspect --format "$fmt" "$1") || return 1
    [[ $seen == "$1 $image /$run-$pg $run" ]]
}

on_exit() {
    local rc=$? left own
    trap - EXIT
    trap '' INT TERM HUP
    left=$(containers) || exit 2
    if [[ -n $left ]]; then
        owned "$left" || exit 2
        dock container rm --force --volumes "$left" >/dev/null || exit 2
        left=$(containers) || exit 2
        [[ -z $left ]] || exit 2
        rc=2
    fi
    own=$(images) || exit 2
    if [[ -n $own ]]; then
        [[ $own == "${image:-}" && $own =~ ^sha256:[0-9a-f]{64}$ ]] || exit 2
        dock image rm --no-prune "$own" >/dev/null || exit 2
        left=$(images) || exit 2
        [[ -z $left ]] || exit 2
        echo "G8_RETIRED $profile $own"
    fi
    exit "$rc"
}

create() {
    id=$(dock create --rm --pull=never --name "$run-$pg" --label "$label" \
        --cidfile "$job/$pg.cid" --network none --read-only --init --log-driver none \
        --pids-limit 128 --memory=3072m --tmpfs /var/lib/postgresql:rw,size=2048m,mode=1777 \
        --tmpfs /tmp:rw,size=512m,mode=1777 --entrypoint /usr/bin/env "$image" \
        -i HOME=/var/lib/postgresql LC_ALL=C PATH="/usr/lib/postgresql/$pg/bin:/usr/bin:/bin" \
        /bin/bash /opt/drills/g8.sh "$pg" "$binary" judge)
    [[ $(containers) == "$id" ]]
    owned "$id"
    dock container inspect "$id" | jq -e '.[0] |
        (.HostConfig | .AutoRemove and .NetworkMode=="none" and .ReadonlyRootfs
        and (.PublishAllPorts|not) and (.Binds|length)==0 and (.PortBindings|length)==0
        and .Tmpfs=={"/var/lib/postgresql":"rw,size=2048m,mode=1777",
                     "/tmp":"rw,size=512m,mode=1777"})
        and all(.Mounts[]; .Type=="tmpfs" and (.Destination=="/var/lib/postgresql"
            or .Destination=="/tmp"))' >/dev/null
    echo "G8_CREATED $profile $pg $id"
}

observe() {
    local out=$job/$pg.jsonl rc=0 score=0 left
    timeout -k 4 250 "${go[@]}" tool test2json -t -p github.com/pg-sage/sidecar/internal/drill \
        "${docker[@]}" start -a "$id" >"$out" 2>"$job/$pg.stderr" || rc=$?
    "${judge[@]}" check "$pg" "$binary" "$out" "$rc" "$profile" >"$job/$pg.report" || score=$?
    tee -a "$job/results" <"$job/$pg.report"
    markers "$out" "$job/$pg.stderr"
    left=$(containers)
    [[ -z $left ]]
    echo "G8_REMOVED $profile $pg $id $rc $score"
    if (( score > status )); then status=$score; fi
}

stage
compile
left=$(containers)
own=$(images)
[[ -z $left && -z $own ]]
trap on_exit EXIT
trap 'exit 130' INT TERM HUP
build
status=0
for pg in 19 18 17 16 15 14; do
    create
    observe
done
aggregate=0
"${judge[@]}" summary "$job/results" "$profile" || aggregate=$?
if (( aggregate > status )); then status=$aggregate; fi
exit "$status"
