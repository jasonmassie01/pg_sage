#!/usr/bin/env bash
# Run on a fresh GitHub-hosted worker only, with no host service connections.
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-extension-c1 ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[0-9]+$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[0-9]+$ ]]
unset PGHOST PGPORT PGUSER PGDATABASE PGDATA PGOPTIONS PGSERVICE PGSERVICEFILE
unset SAGE_TEST_DATABASE_URL SAGE_TEST_SECOND_CLUSTER_URL SAGE_TEST_EXCLUSIVE_URL
readonly major=${PG_MAJOR:?missing source major}
[[ $major =~ ^1[4-8]$ ]]
readonly name="astra-stats-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-pg$major"
readonly base=$PWD/scripts/ci/pg19/copy/stats-copy
readonly dir="$RUNNER_TEMP/$name" label="astra.run=$name"
readonly candidate=${GITHUB_SHA:?missing commit}
[[ $(git rev-parse HEAD) == "$candidate" ]]
mkdir "$dir" "$dir/image"
active=

retire() {
    local cid owner
    if [[ -n $active && -s $active ]]; then
        cid=$(<"$active")
        [[ $cid =~ ^[0-9a-f]{64}$ ]]
        owner=$(docker container inspect --format '{{index .Config.Labels "astra.run"}}' "$cid")
        [[ $owner == "$name" ]]
        docker container stop -t 10 "$cid"
        docker container rm "$cid"
        active=
        echo "CHECK retired $cid"
    fi
}

cleanup() {
    local image owner remaining
    retire
    if [[ -s $dir/iid ]]; then
        image=$(<"$dir/iid")
        [[ $image =~ ^sha256:[0-9a-f]{64}$ ]]
        owner=$(docker image inspect --format '{{index .Config.Labels "astra.run"}}' "$image")
        [[ $owner == "$name" ]]
        docker image rm --no-prune "$image"
    fi
    remaining=$(docker container ls -aq --filter "label=$label")
    [[ -z $remaining ]]
    remaining=$(docker image ls -q --filter "label=$label")
    [[ -z $remaining ]]
    echo "CHECK cleanup $name complete"
}

compile_plan() {
    local src packages=github.com/pg-sage/sidecar/internal
    pushd sidecar >/dev/null
    src=$(mktemp -d plan-XXXXXXXX)
    cp "$base/plan.go.txt" "$src/plan_test.go"
    go version
    go test -c -trimpath -p 2 -cover -covermode=atomic -count=1 \
        -coverpkg="$packages/upgradecheck,$packages/pgversion" \
        -o "$dir/image/plan.test" "./$src"
    popd >/dev/null
    fingerprint=$(sha256sum "$dir/image/plan.test" | cut -d ' ' -f 1)
    [[ $fingerprint =~ ^[0-9a-f]{64}$ ]]
    echo "PLAN build $candidate $fingerprint"
}

score_plan() {
    local file=$1 stage
    for stage in before between fallback; do
        if [[ $(grep -Fxc "PLAN end $stage rc=0 checks=0" "$file") != 1 ]]; then
            plan_status=1
        fi
    done
    if [[ $(grep -c '^PLANLOG === RUN   TestUpgradeStatisticsPlan$' "$file") != 3 ||
        $(grep -c '^PLANLOG --- PASS: TestUpgradeStatisticsPlan (' "$file") != 3 ||
        $(grep -c '^PLANLOG PLAN DATA ' "$file") != 24 ||
        $(grep -c '^PLAN coverage ' "$file") != 6 ]] ||
        grep -Eq '^PLANLOG .*(SKIP|TODO|PENDING)' "$file"; then
        plan_status=1
    fi
}

prepare() {
    local file
    mkdir "$dir/image/stats-copy"
    for file in run.sh checks.sh criteria.sh guard.sql seed.sql snapshot.sql bytes.sql plans.sql; do
        cp "$base/$file" "$dir/image/stats-copy/"
    done
    cp "$base/plan.sh" "$dir/image/stats-copy/"
    cat >"$dir/image/Dockerfile" <<'DOCKER'
FROM pgvector/pgvector:pg19@sha256:982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837

ARG SOURCE
RUN set -eu; \
    case "$SOURCE" in 14|15|16|17|18) ;; *) exit 1 ;; esac; \
    echo 'create_main_cluster = false' >> /etc/postgresql-common/createcluster.conf; \
    apt-get update; \
    apt-get install -y --no-install-recommends "postgresql-$SOURCE"; \
    dpkg-query -W postgresql-19 "postgresql-$SOURCE"; \
    /usr/lib/postgresql/19/bin/pg_upgrade --version; \
    /usr/lib/postgresql/"$SOURCE"/bin/postgres --version

COPY stats-copy/ /opt/study/stats-copy/
COPY plan.test /opt/study/plan.test
USER postgres
WORKDIR /var/lib/postgresql
ENTRYPOINT ["/usr/bin/sleep", "300"]
DOCKER
    (cd "$dir/image" && sha256sum Dockerfile stats-copy/*)
    docker build --pull --load --progress=plain --label "$label" --iidfile "$dir/iid" \
        --build-arg SOURCE="$major" "$dir/image"
    image=$(<"$dir/iid")
    [[ $image =~ ^sha256:[0-9a-f]{64}$ ]]
    docker image inspect --format '{{json .Config.Volumes}}' "$image" \
        | jq -e 'keys == ["/var/lib/postgresql"]'
    echo "CHECK image $image"
}

launch() {
    local index="$1" folder="$2" mounts
    active="$folder/container"
    docker create --pull=never --cidfile "$active" --name "$name-$index" --label "$label" \
        --network none --init --read-only --memory=1g --cpus=2 --pids-limit=160 \
        --tmpfs /tmp:rw,size=128m,mode=1777 \
        --tmpfs /var/lib/postgresql:rw,size=768m,mode=1777 "$image"
    id=$(<"$active")
    [[ $id =~ ^[0-9a-f]{64}$ ]]
    mounts=$(docker container inspect --format '{{json .Mounts}}' "$id")
    jq -e 'all(.[]; .Type == "tmpfs")' <<<"$mounts"
    docker container inspect --format '{{json .HostConfig}}' "$id" \
        | jq -e '.ReadonlyRootfs and .NetworkMode=="none" and
                   (.Tmpfs|keys)==["/tmp","/var/lib/postgresql"]'
    docker start "$id"
    echo "CHECK started $index $id"
}

trial() {
    local mode=$1 folder="$dir/trial-$1" result=0
    mkdir "$folder"
    launch "$mode" "$folder"
    echo "CHECK begin PG$major statistics trial $mode"
    timeout --kill-after=15 210 docker exec "$id" \
        bash /opt/study/stats-copy/run.sh "$major" "$mode" "$fingerprint" \
        | tee "$folder/trial.log" || result=$?
    score_plan "$folder/trial.log"
    echo "CHECK end PG$major statistics trial $mode rc=$result"
    retire
    if (( result != 0 )); then status=1; fi
}

trap cleanup EXIT
echo "CHECK commit $candidate run=$GITHUB_RUN_ID attempt=$GITHUB_RUN_ATTEMPT"
compile_plan
prepare
status=0
plan_status=0
trial default
trial omitted
echo "CHECK both trials finished PG$major status=$status"
echo "PLAN summary PG$major status=$plan_status"
if (( plan_status )); then exit 1; fi
exit "$status"
