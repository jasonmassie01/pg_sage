#!/usr/bin/env bash
set -euo pipefail
[[ $GITHUB_ACTIONS == true && $RUNNER_ENVIRONMENT == github-hosted ]]
[[ $GITHUB_REPOSITORY == jasonmassie01/pg_sage && $G7_MAJOR =~ ^(18|19)$ ]]
[[ $GITHUB_REF == refs/heads/codex/pg19-job-schema-c2 ]]
[[ $(git rev-parse HEAD:sidecar) == "$G7_PRODUCT" ]]
container=$PG_SAGE_E2E_PG_CONTAINER
[[ $container == "astra-schema-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT" ]]
[[ $PG_SAGE_E2E_PG_PORT == 56085 && $PG_SAGE_E2E_API_PORT == 56086 ]]
[[ $PG_SAGE_E2E_METRICS_PORT == 56087 && $PG_SAGE_E2E_KEYLESS_PORT == 56088 ]]
[[ $PG_SAGE_E2E_KEYLESS_METRICS_PORT == 56089 ]]
export PG_SAGE_E2E_WORKDIR="$RUNNER_TEMP/$container"
export g7="$PWD/scripts/ci/pg19/job-schema" out="$RUNNER_TEMP/schema-evidence"
fixture=scripts/ci/full-surface-fixture.sh
trial=scripts/ci/astra-fixture.sh
workdir=$PG_SAGE_E2E_WORKDIR

space() {
  local kb
  kb=$(df -Pk "$RUNNER_TEMP" | awk 'NR==2{print $4}')
  echo "SCHEMA_BUDGET_KB $kb"
  ((kb >= 20000000))
}

owned() {
  [[ $(docker inspect -f '{{index .Config.Labels "astra.owner"}}' "$container") == "$container" ]]
}

start() {
  space
  mkdir "$out"
  [[ ! -e $workdir && ! -e $trial ]]
  ! docker image inspect "$container" >/dev/null 2>&1 || exit 1
  ! docker container inspect "$container" >/dev/null 2>&1 || exit 1
  git diff --exit-code --quiet HEAD -- sidecar e2e "$fixture"
  if [[ $G7_MAJOR == 19 ]]; then
    docker build -q -t "$container" -f scripts/ci/pg19/Dockerfile scripts/ci/images
  else
    local base=ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg18-r2
    docker pull -q "$base"
    docker tag "$base" "$container"
  fi
  PG_SAGE_E2E_IMAGE=$(docker image inspect "$container" --format '{{.Id}}')
  export PG_SAGE_E2E_IMAGE
  printf '%s\n' "$PG_SAGE_E2E_IMAGE" >"$out/image.txt"
  [[ $(grep -c '^  docker run -d ' "$fixture") == 1 ]]
  [[ $(grep -c '^  export_env$' "$fixture") == 1 ]]
  source "$g7/measure.sh"
  export -f space schema_trial fingerprint
  local flags='--rm --label "astra.owner=$container"'
  flags+=' --tmpfs /var/lib/postgresql:rw,size=2048m,mode=1777'
  sed -e '/^  docker run -d /i\  space' \
    -e "s|^  docker run -d |  docker run $flags -d |" \
    -e '/^  build_binaries$/i\  space' \
    -e '/^  export_env$/a\  schema_trial' "$fixture" >"$trial"
  bash -n "$trial"
  bash "$trial" "$G7_MAJOR"
  owned
  [[ $(wc -l <"$out/exits.txt") == 6 ]]
}

page() {
  owned
  space
  cd e2e
  npm ci --no-audit --no-fund >/dev/null
  npx playwright install --with-deps chromium >"$workdir/install.log"
  [[ $(grep -c '^  // Verifies stat cards' dashboard.spec.ts) == 1 ]]
  sed '/^  \/\/ Verifies stat cards/,$d' dashboard.spec.ts >observer.spec.ts
  cat >>observer.spec.ts <<'TS'
  test('measure the live schema review', async ({page}) => {
    test.setTimeout(90000)
    const observer = require('../scripts/ci/pg19/job-schema/g7-page.cjs')
    const rows = await observer.observe(page, 'testdb', Number(process.env.G7_MAJOR))
    expect(rows).toHaveLength(3)
    const output = process.env.RUNNER_TEMP + '/schema-evidence/page.json'
    require('node:fs').writeFileSync(output, JSON.stringify(rows))
  })
})
TS
  local rc=0
  npx playwright test observer.spec.ts --workers=1 --project=chromium --retries=0 \
    --reporter=list >"$workdir/browser.log" 2>&1 || rc=$?
  grep -Eo 'G7_PAGE_DONE [0-9]+|[0-9]+ (failed|skipped|passed)|ObservationError: [a-z -]+' \
    "$workdir/browser.log" || true
  source "$g7/measure.sh"
  psql_in() {
    docker exec -i "$container" psql -XqAt -U postgres -v ON_ERROR_STOP=1 "$@"
  }
  verify_server
  ((rc == 0))
  jq -e 'length == 3' "$out/page.json" >/dev/null
}

down() {
  if docker container inspect "$container" >/dev/null 2>&1; then
    owned
    bash "$fixture" down
  fi
  if [[ -s $out/image.txt ]]; then
    [[ $(docker image inspect "$container" --format '{{.Id}}') == "$(cat "$out/image.txt")" ]]
    docker image rm --no-prune "$container" >/dev/null
    ! docker image inspect "$container" >/dev/null 2>&1 || exit 1
  fi
  ! docker container inspect "$container" >/dev/null 2>&1 || exit 1
  echo 'SCHEMA_RETIRED'
}

case $1 in
  start) start ;;
  page) page ;;
  down) down ;;
  *) exit 1 ;;
esac
