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
readonly name="astra-toast-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-pg$major"
readonly base=$PWD/scripts/ci/pg19/copy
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

compile_guide() {
    local src packages=github.com/pg-sage/sidecar/internal
    pushd sidecar >/dev/null
    src=$(mktemp -d guide-XXXXXXXX)
    cp "$base/guide.go.txt" "$src/guide_test.go"
    go version
    go test -c -trimpath -p 2 -cover -covermode=atomic -count=1 \
        -coverpkg="$packages/upgradecheck,$packages/pgversion" \
        -o "$dir/image/guide.test" "./$src"
    popd >/dev/null
    fingerprint=$(sha256sum "$dir/image/guide.test" | cut -d ' ' -f 1)
    [[ $fingerprint =~ ^[0-9a-f]{64}$ ]]
    echo "GUIDE build $candidate $fingerprint"
}

score_guide() {
    local file=$1 stage
    for stage in before between fallback; do
        if [[ $(grep -Fxc "GUIDE end $stage rc=0 checks=0" "$file") != 1 ]]; then
            guide_status=1
        fi
    done
    if [[ $(grep -c '^GUIDELOG === RUN   TestCompressionGuide$' "$file") != 3 ||
        $(grep -c '^GUIDELOG --- PASS: TestCompressionGuide (' "$file") != 3 ||
        $(grep -c '^GUIDELOG GUIDEDATA ' "$file") != 18 ||
        $(grep -c '^GUIDE coverage ' "$file") != 6 ]] ||
        grep -Eq '^GUIDELOG .*(SKIP|TODO|PENDING)' "$file"; then
        guide_status=1
    fi
}

prepare() {
    cp "$base/Dockerfile" "$dir/image/"
    cp -R "$base/toast-path" "$dir/image/"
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
    local index=$1 folder="$dir/trial-$1" result=0
    mkdir "$folder"
    launch "$index" "$folder"
    echo "CHECK begin PG$major toast trial $index"
    timeout --kill-after=15 210 docker exec "$id" \
        bash /opt/study/toast-path/run.sh "$major" "$fingerprint" \
        | tee "$folder/trial.log" || result=$?
    score_guide "$folder/trial.log"
    python3 -B -S "$base/stored_advice.py" "$major" <"$folder/trial.log" || stored_status=1
    if [[ $(grep -c '^STORED|.*|status|0$' "$folder/trial.log") != 3 ]]; then
        stored_status=1
    fi
    echo "CHECK end PG$major toast trial $index rc=$result"
    retire
    if (( result != 0 )); then status=1; fi
}

trap cleanup EXIT
echo "CHECK commit $candidate"
compile_guide
prepare
status=0
guide_status=0
stored_status=0
trial 1
trial 2
echo "CHECK both trials finished PG$major status=$status"
echo "GUIDE summary PG$major status=$guide_status"
echo "STORED summary PG$major status=$stored_status"
if (( stored_status )); then exit 1; fi
if (( guide_status )); then exit 1; fi
exit "$status"
