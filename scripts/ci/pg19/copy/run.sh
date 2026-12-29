#!/usr/bin/env bash
# Run on a fresh GitHub-hosted worker only, with no host service connections.
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-copy-c1 ]]
[[ ${GITHUB_RUN_ID:-} =~ ^[0-9]+$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[0-9]+$ ]]
unset PGHOST PGPORT PGUSER PGDATABASE PGDATA PGOPTIONS PGSERVICE PGSERVICEFILE
unset SAGE_TEST_DATABASE_URL SAGE_TEST_SECOND_CLUSTER_URL SAGE_TEST_EXCLUSIVE_URL
readonly major=${PG_MAJOR:?missing source major}
[[ $major =~ ^1[4-8]$ ]]
readonly name="astra-copy-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-pg$major"
readonly root=$PWD base=$PWD/scripts/ci/pg19/copy
readonly dir="$RUNNER_TEMP/$name" label="astra.run=$name"
readonly release=956ad67325442f3e8d7f98cd8a4fb750517a5dbe
readonly candidate=${GITHUB_SHA:?missing commit}
[[ $(git rev-parse HEAD) == "$candidate" ]]
[[ $(git -C release-source rev-parse HEAD) == "$release" ]]
mkdir "$dir" "$dir/image"
active=
status=0

build() {
    local checkout="$1" binary="$2" revision="$3" src packages
    packages=github.com/pg-sage/sidecar/internal
    cd "$checkout/sidecar"
    src=$(mktemp -d planner-XXXXXXXX)
    cp "$base/planner.go.txt" "$src/main.go"
    # Explicitly select main for the hooks that write GOCOVERDIR at exit.
    go build -trimpath -p 2 -cover \
        -coverpkg="$packages/upgradecheck,$packages/pgversion,./$src" \
        -ldflags="-X=main.pin=$revision" -o "$dir/image/$binary" "./$src"
    cd "$root"
    echo "CHECK build $binary $revision"
}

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

prepare() {
    cd "$base"
    bash test-restore.sh "$dir/transcripts"
    python3 -B -m unittest -v test_observations 2>&1 | tee "$dir/controls"
    if grep -Eiw 'SKIP|TODO|PENDING|skipped|expected failures' "$dir/controls"; then exit 3; fi
    python3 -B -c 'from observations import cases; import sys
for i, case in enumerate(cases(int(sys.argv[1]))): print(i, *case)' "$major" >"$dir/plan"
    [[ $(wc -l <"$dir/plan") == 15 ]]
    go version
    build "$root/release-source" release "$release"
    build "$root" candidate "$candidate"
    cp "$base/case.sh" "$base/restore.sh" "$base/Dockerfile" "$dir/image/"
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

collect_profiles() {
    local dest="$1" scope="$2" program expected meta counters
    for program in release candidate; do
        mkdir "$dest/$program"
        # Read the runner's in-memory profiles from the live mount namespace.
        docker exec "$id" tar -C "/tmp/$program" -cf - . | tar -C "$dest/$program" -xf -
        expected=1
        if [[ $program == candidate && ( $scope == temp || $scope == both ) ]]; then
            expected=2
        fi
        meta=$(find "$dest/$program" -type f -name 'covmeta.*' -size +0c | wc -l)
        counters=$(find "$dest/$program" -type f -name 'covcounters.*' -size +0c | wc -l)
        echo "CHECK profile $program metadata=$meta counters=$counters want=$expected"
        if ((meta != 1 || counters != expected)); then
            echo "CHECK incomplete profile $program"
            exit 5
        fi
    done
}

trial() {
    local i="$1" folder="$dir/trial-$1" exit_case=0 score=0
    shift
    mkdir "$folder"
    launch "$i" "$folder"
    timeout 210 docker exec "$id" bash /opt/study/case.sh "$major" "$@" \
        >"$folder/observations" || exit_case=$?
    python3 -B "$base/summarize.py" "$major" "$i" "$candidate" \
        <"$folder/observations" || score=$?
    echo "CHECK result $i case=$exit_case score=$score"
    if ((exit_case == 0)); then collect_profiles "$folder" "$1"; fi
    retire
    if ((exit_case != 0)); then exit 2; fi
    if ((score > 0)); then status=1; fi
    if ((i == 0 && score > 0)); then exit 4; fi
}

coverage() {
    local program paths pkg
    for program in release candidate; do
        paths=$(printf '%s,' "$dir"/trial-*/"$program")
        echo "CHECK profiles $program"
        go tool covdata percent -i="${paths%,}"
        go tool covdata func -i="${paths%,}" >"$dir/$program.txt"
        grep -E '^total[[:space:]]+\(statements\)[[:space:]]+[.0-9]+%$' "$dir/$program.txt"
        for pkg in upgradecheck pgversion; do
            grep -q -F "/internal/$pkg/" "$dir/$program.txt"
        done
    done
}

trap cleanup EXIT
prepare
while read -r index scope key value; do
    echo "CHECK trial pg=$major index=$index scope=$scope setting=$key value=$value"
    trial "$index" "$scope" "$key" "$value"
done <"$dir/plan"
coverage
echo "CHECK completed 15 cases from PG$major"
exit "$status"
