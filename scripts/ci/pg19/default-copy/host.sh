#!/usr/bin/env bash
# Supplemental Actions diagnostic. Never run against a local installation.
set -euo pipefail
shopt -s inherit_errexit
umask 077
[[ $# == 0 && ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${RUNNER_OS:-} == Linux && ${GITHUB_EVENT_NAME:-} == push ]]
[[ ${GITHUB_REPOSITORY:-} == jasonmassie01/pg_sage && $PWD == "$GITHUB_WORKSPACE" ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-say-c1 ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[1-9][0-9]{0,19}$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[1-9][0-9]{0,4}$ ]]
[[ ${GITHUB_SHA:-} =~ ^[0-9a-f]{40}$ && ${RUNNER_TEMP:-} == /* && -d $RUNNER_TEMP ]]
readonly kit=scripts/ci/pg19/default-copy
readonly run=astra-default-copy-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT
readonly job=$RUNNER_TEMP/$run label=astra.run=$run
readonly digest=982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837
readonly -a localdocker=(env -i PATH="$PATH" HOME="$job/home" LC_ALL=C
    docker --host unix:///var/run/docker.sock)
phase=inputs
image=
id=

inputs() {
    local status f
    [[ $0 == "$kit/host.sh" && $(git rev-parse HEAD) == "$GITHUB_SHA" ]]
    status=$(git status --porcelain --untracked-files=all)
    [[ -z $status ]]
    for f in "$kit"/{host,server}.sh; do
        [[ -f $f && ! -L $f ]]
        git show "HEAD:$f" | cmp -s - "$f"
    done
    mkdir "$job"
    mkdir "$job/home" "$job/build"
    cp "$kit/server.sh" "$job/build/"
    read -r script _ < <(sha256sum "$job/build/server.sh")
    [[ $script =~ ^[0-9a-f]{64}$ ]]
    echo "DC_HOST phase=inputs commit=$GITHUB_SHA server=$script base=$digest"
}

dock() {
    timeout -k 2 8 "${localdocker[@]}" "$@"
}

images() {
    dock image ls -aq --no-trunc --filter "label=$label"
}

containers() {
    dock container ls -aq --no-trunc --filter "label=$label"
}

build() {
    phase=build
    printf 'FROM pgvector/pgvector:pg19@sha256:%s\n' "$digest" >"$job/build/Dockerfile"
    cat >>"$job/build/Dockerfile" <<'RECIPE'
RUN set -eu; \
    echo 'create_main_cluster = false' >> /etc/postgresql-common/createcluster.conf; \
    apt-get update; \
    apt-get install -y --no-install-recommends postgresql-18; \
    for pg in 18 19; do \
        test -x "/usr/lib/postgresql/$pg/bin/pg_ctl"; \
        "/usr/lib/postgresql/$pg/bin/postgres" --version; \
    done
COPY --chmod=0555 server.sh /opt/default-copy/
USER postgres
WORKDIR /var/lib/postgresql
RECIPE
    timeout -k 5 280 "${localdocker[@]}" build --pull --load --no-cache \
        --label "$label" --iidfile "$job/iid" "$job/build" >"$job/build.log" 2>&1
    image=$(<"$job/iid")
    [[ $image =~ ^sha256:[0-9a-f]{64}$ && $(images) == "$image" ]]
    echo "DC_HOST phase=build image=$image"
}

owned() {
    local fmt seen
    [[ $1 =~ ^[0-9a-f]{64}$ ]] || return 1
    fmt='{{.Id}} {{.Image}} {{.Name}} {{index .Config.Labels "astra.run"}}'
    seen=$(dock container inspect --format "$fmt" "$1") || return 1
    [[ $seen == "$1 $image /$run $run" ]]
}

create() {
    phase=create
    local config mounts
    id=$(dock create --pull=never --name "$run" --label "$label" --cidfile "$job/cid" \
        --network none --read-only --init --log-driver none --pids-limit 128 --memory=2g \
        --tmpfs /var/lib/postgresql:rw,size=1024m,mode=1777 \
        --tmpfs /tmp:rw,size=128m,mode=1777 \
        --entrypoint /usr/bin/env "$image" -i HOME=/var/lib/postgresql LC_ALL=C \
        PATH=/usr/lib/postgresql/19/bin:/usr/bin:/bin \
        /bin/bash /opt/default-copy/server.sh "$script")
    [[ $id == "$(<"$job/cid")" && $(containers) == "$id" ]]
    owned "$id"
    config=$(dock container inspect --format '{{json .HostConfig}}' "$id")
    jq -e '.NetworkMode=="none" and .ReadonlyRootfs and (.PublishAllPorts|not)
        and (.Binds|length)==0 and (.PortBindings|length)==0
        and .Tmpfs=={"/var/lib/postgresql":"rw,size=1024m,mode=1777",
                     "/tmp":"rw,size=128m,mode=1777"}' <<<"$config" >/dev/null
    mounts=$(dock container inspect --format '{{json .Mounts}}' "$id")
    jq -e 'all(.[]; .Type=="tmpfs" and (.Destination=="/var/lib/postgresql"
        or .Destination=="/tmp"))' <<<"$mounts" >/dev/null
    echo "DC_HOST phase=create container=$id"
}

require_records() {
    local stage event key file=$job/out
    for stage in control baseline between first restart fallback; do
        for event in catalog effective; do
            [[ $(grep -c "^DC phase=$stage event=$event " "$file") == 1 ]]
        done
    done
    for key in escape_string_warning work_mem; do
        [[ $(grep -cx "DC phase=configure event=statement key=$key sqlstate=00000" "$file") == 1 ]]
    done
    for stage in check copy; do
        [[ $(grep -cx "DC phase=$stage event=native rc=0" "$file") == 1 ]]
        [[ $(grep -c "^DC phase=$stage event=evidence marker_lines=1 " "$file") == 1 ]]
    done
    for stage in between restart fallback; do
        [[ $(grep -c "^DC phase=$stage event=matched " "$file") == 1 ]]
    done
    [[ $(tail -n 1 "$file") == 'DC phase=finish event=result first=none fallback=ok rc=0' ]]
    [[ $(grep -c '^DC phase=finish event=result ' "$file") == 1 ]]
}

observe() {
    phase=observe
    local rc=0 line= count=0 fmt state
    local pattern='^DC( [a-z_][a-z0-9_]*=[a-zA-Z0-9_.:+-]+)+$'
    timeout -k 5 230 "${localdocker[@]}" start -a "$id" >"$job/out" 2>"$job/err" || rc=$?
    while IFS= read -r line; do
        [[ $line =~ $pattern && ${#line} -le 700 && $count -lt 128 ]]
        printf '%s\n' "$line"
        count=$((count + 1))
    done <"$job/out"
    owned "$id"
    fmt='{{.State.Status}} {{.State.ExitCode}} {{.State.OOMKilled}} {{.State.Dead}}'
    state=$(dock container inspect --format "$fmt" "$id")
    echo "DC_HOST phase=observe cli=$rc state=${state// /,} records=$count"
    [[ $rc == 0 && $state == 'exited 0 false false' && ! -s $job/err ]]
    require_records
}

retire() {
    local remaining gone own
    remaining=$(containers) || return 1
    [[ -z $id || $remaining == "$id" ]] || return 1
    if [[ -n $remaining ]]; then
        owned "$remaining" || return 1
        gone=$(dock container rm --force --volumes "$remaining") || return 1
        [[ $gone == "$remaining" ]] || return 1
        echo "DC_HOST phase=removed container=$gone"
    fi
    remaining=$(containers) || return 1
    [[ -z $remaining ]] || return 1
    own=$(images) || return 1
    [[ -z $image || $own == "$image" ]] || return 1
    if [[ -n $own ]]; then
        [[ $own == "$image" && $own =~ ^sha256:[0-9a-f]{64}$ ]] || return 1
        dock image rm --no-prune "$own" >/dev/null || return 1
        echo "DC_HOST phase=removed image=$own"
    fi
    remaining=$(images) || return 1
    [[ -z $remaining ]] || return 1
    echo 'DC_HOST phase=retired containers=0 images=0'
}

on_exit() {
    local rc=$?
    trap - EXIT
    trap '' INT TERM HUP
    echo "DC_HOST phase=$phase rc=$rc"
    if ! retire; then
        echo "DC_HOST phase=retirement_failed prior=$rc"
        exit 2
    fi
    if (( rc == 0 )); then
        echo "DC_HOST phase=done commit=$GITHUB_SHA"
    fi
    exit "$rc"
}

inputs
existing=$(containers)
existing_images=$(images)
[[ -z $existing && -z $existing_images ]]
trap on_exit EXIT
trap 'exit 130' INT TERM HUP
build
create
observe
