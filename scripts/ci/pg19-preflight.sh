#!/usr/bin/env bash
set -euo pipefail
[[ $GITHUB_ACTIONS == true && $RUNNER_ENVIRONMENT == github-hosted && $1 =~ ^(17|19)$ ]]
[[ $GITHUB_REPOSITORY == jasonmassie01/pg_sage && $GITHUB_SHA == "$(git rev-parse HEAD)" ]]
pg=$1
run=astra-preflight-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-$pg
out=$RUNNER_TEMP/results
mkdir "$out"
guard() {
  local free
  free=$(df -Pk / | awk 'NR==2 {print $4}')
  echo "PREFLIGHT_DISK $1 $free"
  [[ $free =~ ^[0-9]+$ && $free -ge 4194304 ]]
}
names=()
cleanup() {
  local status=$? id
  trap - EXIT
  for id in "${names[@]}"; do
    if [[ $(docker inspect -f '{{index .Config.Labels "astra.owner"}}' "$id") == "$run" ]]
    then
      docker rm -fv "$id" >/dev/null || status=2
    else
      status=2
    fi
  done
  if docker image inspect "$run" >/dev/null 2>&1; then
    docker image rm --no-prune "$run" >/dev/null || status=2
  fi
  echo "PREFLIGHT_END $pg status=$status"
  exit "$status"
}
trap cleanup EXIT
(( $(awk '/MemAvailable/ {print $2}' /proc/meminfo) >= 7000000 ))
guard image
data=/var/lib/postgresql
if ((pg == 19)); then
  docker build -q -t "$run" -f scripts/ci/pg19/Dockerfile scripts/ci/images
else
  data+=/data
  base=ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg17-r2
  docker pull -q "$base"
  docker tag "$base" "$run"
fi
for port in 56051 56052; do
  guard "$port"
  id=$(docker run --pull=never --rm -d --name "$run-$port" --label "astra.owner=$run" \
    --tmpfs "$data:rw,size=3072m,mode=1777" --shm-size=256m \
    -p "127.0.0.1:$port:5432" -e POSTGRES_HOST_AUTH_METHOD=trust "$run")
  names+=("$id")
  [[ $(docker port "$id" 5432/tcp) == "127.0.0.1:$port" ]]
  bash scripts/ci/verify-test-postgres.sh "$id" "$pg"
  docker exec "$id" psql -XqAtU postgres -c 'SELECT system_identifier FROM pg_control_system()'
done
url=postgres://postgres@127.0.0.1
export SAGE_TEST_DATABASE_URL="$url:56051/postgres?sslmode=disable"
export SAGE_TEST_EXCLUSIVE_URL="$url:56052/postgres?sslmode=disable"
cd sidecar
status=0
run_program() {
  local package=$1 name=$2
  shift 2
  guard "$name"
  local raw=$RUNNER_TEMP/$name.jsonl
  go test -count=1 -cover -tags=integration -json -timeout=12m "$@" "$package" \
    >"$raw" 2>"$raw.err" || status=1
  grep -cE 'SKIP|TODO|PENDING' "$raw" "$raw.err" || [[ $? == 1 ]]
  grep -E '\.go:[0-9]+:' "$raw.err" | head -20 || true
  jq -r 'select(.Action=="build-output") | .Output
    |select(test("\\.go:[0-9]+:")) |select(test("://|password|token|credential|dsn=";"i")|not)
    | .[:240]' "$raw" | head -20 || true
  jq -c 'select(.Action=="fail" or .Action=="pass" or .Action=="skip" or
    ((.Output//"")|test("coverage:|SKIP|TODO|PENDING"))) |
    {Test,Action,Output}' "$raw" >"$out/$name.jsonl"
  jq -r 'select(.Action=="fail" or (.Output//""|test("coverage:"))) |
    ["PREFLIGHT_RESULT",.Package,.Action,.Test,.Output] | @tsv' "$raw" | head -70 || true
  jq -sc '[.[]|select(.Action=="fail")|.Test] as $failed |
    .[]|select(.Action=="output" and (.Test as $t|$failed|index($t))!=null)
    |select(.Output|test("://|password|token|credential|\\bdsn=";"i")|not)
    |{Test,Action,Output:(.Output[:4096])}' "$raw" >"$out/$name-fail.jsonl"
}
file=./internal/autonomy/measure_catalog_db_test.go
[[ ! -e $file && $pg = 17 ]]
cat >"$file" <<'GO'
package autonomy

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/perfgate"
)

func TestMeasureCatalogShapes(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	pool := requireAutonomyDB(t)
	if err := perfgate.BuildCatalog(ctx, pool, perfgate.LargeScale()); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(context.Background()); err != nil {
			t.Errorf("end read comparison: %v", err)
		}
	}()
	if _, err := tx.Exec(ctx, "SET LOCAL stats_fetch_consistency = snapshot"); err != nil {
		t.Fatal(err)
	}
	want := schemaShapeRows(t, tx, viewSchemaShapesSQL)
	tables := 0
	for _, row := range want {
		tables += len(row.Tables)
	}
	if tables < 5000 || len(want) < 100 {
		t.Fatalf("catalog too small: %d tables, %d schemas", tables, len(want))
	}
	for _, arm := range []string{"A", "B"} {
		query := map[string]string{"A": viewSchemaShapesSQL, "B": schemaShapesSQL}[arm]
		recordShapeNodes(t, tx, arm, query)
	}
	for i, arm := range "ABBABAABBAABABBA" {
		query := map[rune]string{'A': viewSchemaShapesSQL, 'B': schemaShapesSQL}[arm]
		started := time.Now()
		actual := schemaShapeRows(t, tx, query)
		elapsed := time.Since(started)
		if !reflect.DeepEqual(actual, want) {
			t.Fatalf("round %d: catalog shape or activity changed in arm %c", i, arm)
		}
		t.Logf("MEASURE %d %c %d %d %d", i, arm, elapsed.Microseconds(), tables, len(want))
	}
}

func recordShapeNodes(t *testing.T, tx pgx.Tx, arm, query string) {
	t.Helper()
	root, err := testdb.Explain(t.Context(), tx, "ANALYZE, BUFFERS, TIMING OFF", query)
	if err != nil {
		t.Fatal(err)
	}
	root.Walk(func(n testdb.PlanNode) {
		if n.Relation != "" {
			t.Logf("MEASURE_NODE %s %s %s rows %.0f loops %.0f",
				arm, n.Relation, n.NodeType, n.ActualRows, n.ActualLoops)
		}
	})
}
GO
run_program ./internal/autonomy autonomy -run '^TestMeasureCatalogShapes$'
jq -r 'select(.Action=="output" and (.Output|contains("MEASURE"))) | .Output' \
  "$RUNNER_TEMP/autonomy.jsonl" | sed 's/.*MEASURE/MEASURE/' | grep '^MEASURE' || status=1
jq -es 'any(.[]; .Action=="pass" and .Test=="TestMeasureCatalogShapes")
  and all(.[]; .Action!="skip" and .Action!="fail")' "$out/autonomy.jsonl" >/dev/null || status=1
exit "$status"
