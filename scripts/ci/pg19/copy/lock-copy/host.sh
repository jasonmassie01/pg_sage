#!/usr/bin/env bash
# Disposable hosted runner only. One new container for one source and arm.
set -euo pipefail
shopt -s inherit_errexit
umask 077
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_REPOSITORY:-} == jasonmassie01/pg_sage && ${GITHUB_EVENT_NAME:-} == push ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-lock-c1 && $PWD == "$GITHUB_WORKSPACE" ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[1-9][0-9]{0,19}$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[1-9][0-9]{0,4}$ ]]
[[ ${GITHUB_SHA:-} =~ ^[0-9a-f]{40}$ ]]
[[ ${PG_MAJOR:-} =~ ^1[4-8]$ && ${LOCK_ARM:-} =~ ^(clean|carry)$ ]]
[[ $PG_MAJOR == 18 && $LOCK_ARM == clean ]] # Pilot only.
unset PGHOST PGPORT PGUSER PGDATABASE PGDATA PGOPTIONS PGSERVICE PGSERVICEFILE
unset SAGE_TEST_DATABASE_URL SAGE_TEST_SECOND_CLUSTER_URL SAGE_TEST_EXCLUSIVE_URL
readonly release=956ad67325442f3e8d7f98cd8a4fb750517a5dbe
readonly prior=2d1a39a6b203f391069429c5c5b6619121a8eb86
readonly candidate=$GITHUB_SHA
readonly kit=$PWD/candidate/scripts/ci/pg19/copy/lock-copy
readonly name=astra-lock-pg$PG_MAJOR-$LOCK_ARM-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT
readonly job=$RUNNER_TEMP/$name
readonly image=$job/image
readonly digest=982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837
readonly base=pgvector/pgvector:pg19@sha256:$digest
export LC_ALL=C GOENV=off GOWORK=off GOFLAGS=-mod=readonly
export GOCACHE=$job/go-build GOMODCACHE=$job/go-mod
mkdir "$job" "$image"

verify() {
    local role head changes containers images
    for role in candidate release prior; do
        head=$(git -C "$role" rev-parse --verify HEAD)
        changes=$(git -C "$role" status --porcelain --untracked-files=all)
        [[ $head == "${!role}" && -z $changes ]]
        printf '%s %s\n' "$role" "$head" >>"$job/pins"
    done
    [[ -f $kit/planner_test.go.txt && -f $kit/host.py ]]
    containers=$(docker container ls -aq --filter "label=astra.run=$name")
    images=$(docker image ls -q --filter "label=astra.run=$name")
    [[ -z $containers && -z $images ]]
    python3 -B -S --version >"$job/python"
    docker version --format '{{.Client.Version}} {{.Server.Version}}' >"$job/docker"
}

compile_error() {
    local role=$1
    awk -v role="$role" '
        sent >= 6 || NR > 10000 {exit}
        $1 !~ /^(\.\/)?(lockplan|lockcase|internal\/(upgradecheck|pgversion))\// {next}
        $1 !~ /\/[A-Za-z0-9_]+\.go:[0-9]+(:[0-9]+)?:$/ || length($1) > 120 {next}
        {
            where=$1
            sub(/^.*\//, "", where)
            why="compile error"
            if ($2=="undefined:" && $3 ~ /^[A-Za-z_][A-Za-z_0-9.]*$/ && length($3)<=60)
                why="undefined " $3
            else if (/declared and not used/) why="unused declaration"
            else if (/imported and not used/) why="unused import"
            else if (/redeclared/) why="duplicate declaration"
            else if (/cannot use/) why="incompatible value"
            else if (/syntax error/) why="syntax error"
            else if (/has no field or method/) why="missing field or method"
            else if (/arguments in call/) why="call signature"
            else if (/invalid operation/) why="invalid operation"
            print "LOCKBUILD", role, where, why
            sent++
        }
        END { if (!sent) print "LOCKBUILD", role, "no recognized source location" }
    ' "$job/$role.log"
    return 1
}

compile() {
    local role file namepart pkgs=github.com/pg-sage/sidecar/internal
    for role in release prior candidate; do
        (
            cd "$role/sidecar"
            go version >"$job/go-$role"
            mkdir lockplan
            cp "$kit/planner_test.go.txt" lockplan/lock_planner_test.go
            cmp "$kit/planner_test.go.txt" lockplan/lock_planner_test.go
            go test -c -cover -covermode=atomic -count=1 -trimpath -p 2 \
                -coverpkg="$pkgs/upgradecheck,$pkgs/pgversion" \
                -o "$image/$role.test" ./lockplan >"$job/$role.log" 2>&1 || compile_error "$role"
            if grep -Eq 'SKIP|TODO|PENDING' "$job/$role.log"; then
                echo "LOCKBUILD $role contains a skip or unfinished check"
                exit 1
            fi
        )
    done
    (
        cd candidate/sidecar
        mkdir lockcase
        for file in "$kit"/driver_*.go.txt; do
            namepart=${file##*/}
            [[ $namepart =~ ^driver_[a-z0-9_]+\.go\.txt$ && -f $file && ! -L $file ]]
            cp "$file" "lockcase/${namepart%.txt}"
        done
        go build -trimpath -p 2 -o "$image/lockcase" ./lockcase >"$job/driver.log" 2>&1 \
            || compile_error driver
    )
    chmod 0555 "$image"/{lockcase,*.test}
}

recipe() {
    printf 'FROM %s\n' "$base" >"$image/Dockerfile"
    cat >>"$image/Dockerfile" <<'DOCKER'
ARG SOURCE
RUN set -eu; \
    case "$SOURCE" in 14|15|16|17|18) ;; *) exit 1 ;; esac; \
    echo 'create_main_cluster = false' >> /etc/postgresql-common/createcluster.conf; \
    apt-get update; \
    apt-get install -y --no-install-recommends "postgresql-$SOURCE"; \
    for v in "$SOURCE" 19; do \
        package=$(dpkg-query -W -f='${Version}' "postgresql-$v"); \
        echo "LOCKBUILD package-$v $package"; \
        for tool in postgres initdb pg_controldata pg_ctl pg_upgrade; do \
            version=$("/usr/lib/postgresql/$v/bin/$tool" --version); \
            echo "LOCKBUILD $tool-$v $version"; \
        done; \
    done
COPY lockcase release.test prior.test candidate.test /opt/study/
USER postgres
WORKDIR /var/lib/postgresql
RUN --network=none --mount=type=tmpfs,target=/tmp set -eu; \
    cd /opt/study; \
    for f in lockcase release.test prior.test candidate.test; do \
        sha=$(sha256sum "$f"); echo "LOCKBUILD $f ${sha%% *}"; \
    done; \
    for role in release prior candidate; do \
        d=/tmp/$role; mkdir "$d"; \
        timeout -k 1 10 env -i PATH=/usr/bin:/bin LC_ALL=C HOME="$d" GOCOVERDIR="$d" \
            "./$role.test" -test.gocoverdir="$d" -test.list '^TestLockPlanner$' >"$d/list" 2>&1; \
        [ "$(grep -Fxc TestLockPlanner "$d/list")" = 1 ]; \
        if grep -Eq 'SKIP|TODO|PENDING|^=== RUN |^--- ' "$d/list"; then exit 1; fi; \
        echo "LOCKBUILD probe-$role TestLockPlanner"; \
    done
ENTRYPOINT ["/usr/bin/env","-i","PATH=/usr/bin:/bin","LC_ALL=C",\
"HOME=/var/lib/postgresql","/opt/study/lockcase"]
DOCKER
}

build() {
    local f sha
    local -a labels=(--label "astra.run=$name" --label "astra.base=$base")
    labels+=(--label "astra.candidate=$candidate" --label "astra.prior=$prior")
    labels+=(--label "astra.release=$release")
    for f in lockcase release.test prior.test candidate.test; do
        sha=$(sha256sum "$image/$f")
        labels+=(--label "astra.$f=${sha%% *}")
    done
    docker pull "$base" >"$job/pull.log" 2>&1
    docker image inspect --format '{{.Id}}' "$base" >"$job/base-id"
    docker build --pull --load --no-cache --progress=plain "${labels[@]}" \
        --iidfile "$job/iid" --build-arg SOURCE="$PG_MAJOR" "$image" >"$job/build.log" 2>&1
}

failed_build() {
    echo "LOCKBUILD stopped during $phase"
    if [[ -f $job/build.log ]]; then
        awk '
            /^#[0-9]+ [0-9.]+ LOCKBUILD / {seen++}
            /^#[0-9]+ ERROR:/ {layer=substr($1,2)}
            END {print "LOCKBUILD failed layer", layer+0, "completed records", seen+0}
        ' "$job/build.log"
    fi
}

list_own_image() {
    timeout -k 1 2 docker image ls -aq --no-trunc --filter "label=astra.run=$name"
}

image_fallback() {
    local found iid= observed fmt all
    if [[ -s $job/iid ]]; then iid=$(<"$job/iid") || return 1; fi
    found=$(list_own_image) || return 1
    if [[ -z $found ]]; then
        # Only treat absence as verified after a successful exact inventory.
        if [[ $iid =~ ^sha256:[0-9a-f]{64}$ ]]; then
            all=$(timeout -k 1 2 docker image ls -aq --no-trunc) || return 1
            [[ $'\n'"$all"$'\n' != *$'\n'"$iid"$'\n'* ]] || return 1
        fi
        return 0
    fi
    [[ $found =~ ^sha256:[0-9a-f]{64}$ ]] || return 1
    if [[ $iid =~ ^sha256:[0-9a-f]{64}$ && $found != "$iid" ]]; then return 1; fi
    fmt='{{.Id}} {{index .Config.Labels "astra.run"}} {{index .Config.Labels "astra.candidate"}}'
    observed=$(timeout -k 1 2 docker image inspect --format "$fmt" "$found") || return 1
    [[ $observed == "$found $name $candidate" ]] || return 1
    timeout -k 1 2 docker image rm --no-prune "$found" >/dev/null || return 1
    observed=$(list_own_image) || return 1
    [[ -z $observed ]] || return 1
    echo "LOCKBUILD recovered image $found" >&2
    return 2
}

on_exit() {
    local status=$? recovery=0
    trap - EXIT
    trap '' INT TERM
    if [[ $phase != host ]]; then failed_build; fi
    if [[ $phase == image || $phase == host ]]; then
        image_fallback || recovery=$?
        if (( recovery == 1 )); then echo "LOCKBUILD image retirement unverified" >&2; fi
        if (( recovery != 0 )); then status=1; fi
    fi
    exit "$status"
}

supervise() {
    local pid code
    # A shell-only signal interrupts wait. The child observes this marker and drains.
    trap ': >"$job/interrupted"' INT TERM
    python3 -B -S "$kit/host.py" "$job" &
    pid=$!
    while true; do
        if wait "$pid"; then code=0; else code=$?; fi
        if (( code < 128 )) || ! kill -0 "$pid" 2>/dev/null; then break; fi
    done
    [[ ! -f $job/interrupted ]] || return 1
    return "$code"
}

phase=verification
trap on_exit EXIT
verify
phase=compilation
compile
phase=image
recipe
build
phase=host
supervise
