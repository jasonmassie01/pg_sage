#!/usr/bin/env bash
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_EVENT_NAME:-} == push && ${GITHUB_REPOSITORY:-} == jasonmassie01/pg_sage ]]
[[ ${GITHUB_REF:-} == refs/heads/codex/pg19-selection-c1 && $PWD == "$GITHUB_WORKSPACE" ]]
[[ ${GITHUB_SHA:-} =~ ^[0-9a-f]{40}$ && $# == 0 ]]
readonly prior=8a649c66f94b6d1bc0e949c3984781f1597f5b65
readonly trial=$PWD/candidate/scripts/ci/pg19
readonly source_dir=$trial/address-browser
readonly job=$RUNNER_TEMP/astra-browser-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT
mkdir "$job"
[[ $(git -C control rev-parse HEAD) == "$prior" ]]
[[ $(git -C candidate rev-parse HEAD) == "$GITHUB_SHA" ]]
[[ $(git -C control rev-parse HEAD:sidecar/web) == d7904fd4d4f9f346fa289dc7cbc9eb811786c588 ]]
sha256sum "$source_dir"/{browser.mjs,entry.jsx,host.sh} "$trial"/brief-{build.mjs,index.html} |
    awk '{sub(/^.*\//, "", $2); print "ADDRESS_FILE", $2, $1}'

exercise() (
    local role=$1 code=0 out=$job/$1.log
    cd "$role"
    [[ -z $(git status --porcelain) ]]
    printf 'ADDRESS_INPUT %s %s %s\n' "$role" "$(git rev-parse HEAD)" \
        "$(git rev-parse HEAD:sidecar/web)"
    cd sidecar/web
    chrome="$(command -v google-chrome)"
    test -x "$chrome"
    npm ci --no-audit --no-fund
    export ASTRA_PAGE_DIR
    ASTRA_PAGE_DIR="$(mktemp -d "$RUNNER_TEMP/address.XXXXXXXX")"
    mkdir brief-view
    cp "$trial/brief-index.html" brief-view/index.html
    cp "$trial/brief-build.mjs" brief-build.mjs
    cp "$source_dir/entry.jsx" brief-view/entry.jsx
    cp "$source_dir/browser.mjs" address-browser.mjs
    test ! -e src/App.address-lab.jsx
    cp src/App.jsx src/App.address-lab.jsx
    if grep -q '^function savedNavigation(' src/App.jsx; then
      printf '\nexport { getRoute, savedNavigation }\n' >> src/App.address-lab.jsx
    else
      printf '\nexport { getRoute }\nexport const savedNavigation = undefined\n' \
        >> src/App.address-lab.jsx
    fi
    git diff --exit-code -- src/App.jsx
    node brief-build.mjs >"$job/$role.build"
    timeout -k 5 100 node address-browser.mjs "$chrome" >"$out" 2>&1 || code=$?
    grep -E '^(ADDRESS_|OPTION_TRACE )' "$out"
    printf 'ADDRESS_RESULT %s %s\n' "$role" "$code"
    if grep -Eq 'SKIP|TODO|PENDING' "$out"; then return 1; fi
    if [[ $role == control ]]; then
        [[ $code == 1 && $(grep -c '^ADDRESS_' "$out") == 1 ]]
        jq -e '.=={width:390,peer:"missing",edit:"clear",step:"clear",issue:"saved-address"}' \
            < <(sed -n 's/^ADDRESS_FAILURE //p' "$out") >/dev/null
    else
        [[ $code == 0 && $(grep -c '^ADDRESS_CASE ' "$out") == 8 ]]
        [[ $(grep -c '^ADDRESS_SUMMARY ' "$out") == 1 ]]
        jq -e '.cases==8 and .steps==60 and .reads==48 and .edits==12' \
            < <(sed -n 's/^ADDRESS_SUMMARY //p' "$out") >/dev/null
    fi
)

exercise control
exercise candidate
echo "ADDRESS_DONE $GITHUB_SHA"
