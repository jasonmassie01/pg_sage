#!/usr/bin/env bash
# Disposable hosted runner only. One new container for one source and native transfer.
set -euo pipefail
shopt -s inherit_errexit
umask 077
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_REPOSITORY:-} == jasonmassie01/pg_sage && ${GITHUB_EVENT_NAME:-} == push ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-move-c1 && $PWD == "$GITHUB_WORKSPACE" ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[1-9][0-9]{0,19}$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[1-9][0-9]{0,4}$ ]]
[[ ${GITHUB_SHA:-} =~ ^[0-9a-f]{40}$ ]]
[[ ${PG_MAJOR:-} =~ ^1[4-8]$ ]]
unset PGHOST PGPORT PGUSER PGDATABASE PGDATA PGOPTIONS PGSERVICE PGSERVICEFILE
unset SAGE_TEST_DATABASE_URL SAGE_TEST_SECOND_CLUSTER_URL SAGE_TEST_EXCLUSIVE_URL
readonly input=8b9a260728fd00fc7dcc970fa99af1e421cad83d
readonly templates=8e4b60ae935d954e66c458b88ce1663f1a264643
readonly candidate=$GITHUB_SHA
readonly kit=$PWD/candidate/scripts/ci/pg19/copy/native-ui
readonly name=astra-native-pg$PG_MAJOR-native-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT
readonly job=$RUNNER_TEMP/$name
readonly image=$job/image
readonly digest=982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837
readonly base=pgvector/pgvector:pg19@sha256:$digest
export LC_ALL=C GOENV=off GOWORK=off GOFLAGS=-mod=readonly
export GOCACHE=$job/go-build GOMODCACHE=$job/go-mod
mkdir "$job" "$image"

verify() {
    local role head changes containers images
    head=$(git -C candidate rev-parse --verify HEAD)
    changes=$(git -C candidate status --porcelain --untracked-files=all)
    [[ $head == "$candidate" && -z $changes ]]
    for role in candidate input templates; do
        printf '%s %s\n' "$role" "${!role}" >>"$job/pins"
    done
    [[ -f $kit/native_api_test.go.txt && -f $kit/host.py ]]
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
        $1 !~ /^(\.\/)?(nativecase|internal\/(upgradecheck|api))\// {next}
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
            print "NATIVEBUILD", role, where, why
            sent++
        }
        END { if (!sent) print "NATIVEBUILD", role, "no recognized source location" }
    ' "$job/$role.log"
    return 1
}

compile() {
    local file namepart pkgs=github.com/pg-sage/sidecar/internal
    (
        cd candidate/sidecar
        go version >"$job/go"
        mkdir nativecase
        for file in "$kit"/driver_*.go.txt "$kit"/native_*_test.go.txt; do
            namepart=${file##*/}
            [[ $namepart =~ ^(native|driver)_[a-z0-9_]+\.go\.txt$ && -f $file && ! -L $file ]]
            part=nativecase
            if [[ $namepart == native_*_test.go.txt ]]; then part=internal/api; fi
            dest="$part/${namepart%.txt}"
            [[ ! -e $dest ]]
            cp "$file" "$dest"
            cmp "$file" "$dest"
        done
        go test -c -cover -covermode=atomic -count=1 -trimpath -p 2 \
            -coverpkg="$pkgs/api,$pkgs/upgradecheck" \
            -o "$image/api.test" ./internal/api >"$job/api.log" 2>&1 || compile_error api
        if grep -Eq 'SKIP|TODO|PENDING' "$job/api.log"; then
            echo "NATIVEBUILD api contains a skip or unfinished check"
            exit 1
        fi
        go build -trimpath -p 2 -o "$image/nativecase" ./nativecase >"$job/driver.log" 2>&1 \
            || compile_error driver
    )
}

browser() {
    local web="$PWD/candidate/sidecar/web"
    (
        cd "$web"
        node --version >"$job/node"
        npm --version >"$job/npm"
        [[ $(<"$job/node") =~ ^v22\. ]]
        npm ci --no-audit --no-fund >"$job/npm.log" 2>&1
        mkdir brief-view
        cp "$kit/entry.jsx" brief-view/
        cp "$kit/../../brief-index.html" brief-view/index.html
        cp "$kit/../../brief-build.mjs" .
        ASTRA_PAGE_DIR="$job/site" node brief-build.mjs >"$job/page.log" 2>&1
        mkdir "$image/site" "$image/node_modules" "$image/node_modules/@playwright"
        cp "$job/site/index.html" "$image/site/"
        cp -r "$job/site/assets" "$image/site/"
        cp "$(command -v node)" "$image/node"
        cp "$kit/browser.mjs" "$image/"
        cp -r node_modules/{playwright,playwright-core} "$image/node_modules/"
        cp -r node_modules/@playwright/test "$image/node_modules/@playwright/"
        ./node_modules/.bin/playwright --version >"$job/playwright"
        cd "$image/site"
        sha256sum index.html assets/* >../assets.sha256
    )
}

recipe() {
    printf 'FROM %s\n' "$base" >"$image/Dockerfile"
    cat >>"$image/Dockerfile" <<'DOCKER'
ARG SOURCE
RUN set -eu; \
    case "$SOURCE" in 14|15|16|17|18) ;; *) exit 1 ;; esac; \
    echo 'create_main_cluster = false' >> /etc/postgresql-common/createcluster.conf; \
    apt-get update; \
    apt-get install -y --no-install-recommends "postgresql-$SOURCE" chromium fonts-liberation; \
    for v in "$SOURCE" 19; do \
        package=$(dpkg-query -W -f='${Version}' "postgresql-$v"); \
        echo "NATIVEBUILD package-$v $package"; \
        for tool in postgres initdb pg_controldata pg_ctl pg_upgrade; do \
            version=$("/usr/lib/postgresql/$v/bin/$tool" --version); \
            echo "NATIVEBUILD $tool-$v $version"; \
        done; \
    done
COPY --chmod=0555 nativecase api.test node browser.mjs assets.sha256 /opt/native/
COPY --chmod=0555 node_modules/ /opt/native/node_modules/
COPY --chmod=0555 site/ /opt/native/site/
USER postgres
WORKDIR /var/lib/postgresql
RUN --network=none --mount=type=tmpfs,target=/tmp set -eu; \
    cd /opt/native; \
    for f in nativecase api.test node browser.mjs assets.sha256; do \
        sha=$(sha256sum "$f"); echo "NATIVEBUILD $f ${sha%% *}"; \
    done; \
    version=$(chromium --version); echo "NATIVEBUILD chromium $version"; \
    version=$(./node --version); echo "NATIVEBUILD runtime $version"; \
    version=$(./node node_modules/playwright/cli.js --version); \
    echo "NATIVEBUILD playwright $version"; \
    cd site; sha256sum --check ../assets.sha256 --quiet
ENTRYPOINT ["/usr/bin/env","-i","PATH=/usr/bin:/bin","LC_ALL=C",\
"HOME=/var/lib/postgresql","/opt/native/nativecase"]
DOCKER
}

build() {
    local f sha
    local -a labels=(--label "astra.run=$name" --label "astra.base=$base")
    labels+=(--label "astra.candidate=$candidate" --label "astra.input=$input")
    labels+=(--label "astra.templates=$templates")
    for f in nativecase api.test node browser.mjs assets.sha256; do
        sha=$(sha256sum "$image/$f")
        labels+=(--label "astra.$f=${sha%% *}")
    done
    docker pull "$base" >"$job/pull.log" 2>&1
    docker image inspect --format '{{.Id}}' "$base" >"$job/base-id"
    docker build --pull --load --no-cache --progress=plain "${labels[@]}" \
        --iidfile "$job/iid" --build-arg SOURCE="$PG_MAJOR" "$image" >"$job/build.log" 2>&1
}

failed_build() {
    echo "NATIVEBUILD stopped during $phase"
    if [[ -f $job/build.log ]]; then
        awk '
            /^#[0-9]+ [0-9.]+ NATIVEBUILD / {seen++}
            /^#[0-9]+ ERROR:/ {layer=substr($1,2)}
            END {print "NATIVEBUILD failed layer", layer+0, "completed records", seen+0}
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
    echo "NATIVEBUILD recovered image $found" >&2
    return 2
}

on_exit() {
    local status=$? recovery=0
    trap - EXIT
    trap '' INT TERM
    if [[ $phase != host ]]; then failed_build; fi
    if [[ $phase == image || $phase == host ]]; then
        image_fallback || recovery=$?
        if (( recovery == 1 )); then echo "NATIVEBUILD image retirement unverified" >&2; fi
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
phase=browser
browser
phase=image
recipe
build
phase=host
supervise
