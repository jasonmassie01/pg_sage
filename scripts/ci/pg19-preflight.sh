#!/usr/bin/env bash
set -euo pipefail
[[ $GITHUB_ACTIONS == true && $RUNNER_ENVIRONMENT == github-hosted && $1 =~ ^1[4-9]$ ]]
[[ $GITHUB_REPOSITORY == jasonmassie01/pg_sage && $GITHUB_SHA == "$(git rev-parse HEAD)" ]]
pg=$1
run=astra-preflight-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-$pg
out=$RUNNER_TEMP/results
mkdir "$out"
guard() {
  local free
  free=$(df -Pk / | awk 'NR==2 {print $4}')
  echo "PREFLIGHT_DISK $1 $free"
  [[ $free =~ ^[0-9]+$ && $free -ge 12582912 ]]
}
names=()
volumes=()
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
  for v in "${volumes[@]}"; do
    owner=$(docker volume inspect -f '{{index .Labels "astra.owner"}}' "$v")
    if [[ $owner == "$run" ]]; then
      docker volume rm "$v" >/dev/null || status=2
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
guard image
data=/var/lib/postgresql
if ((pg == 19)); then
  docker build -q -t "$run" -f scripts/ci/pg19/Dockerfile scripts/ci/images
else
  if ((pg < 18)); then data+=/data; fi
  base=ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg${pg}-r2
  docker pull -q "$base"
  docker tag "$base" "$run"
fi
for port in 56051 56052; do
  guard "$port"
  v="$run-$port-data"
  if docker volume inspect "$v" >/dev/null 2>&1; then exit 2; fi
  docker volume create --label "astra.owner=$run" "$v" >/dev/null
  volumes+=("$v")
  id=$(docker run --pull=never --rm -d --name "$run-$port" --label "astra.owner=$run" \
    --mount "type=volume,src=$v,dst=$data" --shm-size=256m \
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
  go test -count=1 -cover -tags="${tags:-integration}" -json -timeout=12m "$@" "$package" \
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
flags=()
if [[ $pg == 17 ]]; then flags=(-race); fi
run_program ./internal/firstlook firstlook "${flags[@]}"
jq -es '[.[] | select(.Action=="pass") | .Test] as $ok |
  (["TestSequenceReportInput","TestSequenceReportRawLimit","TestSequencesSQLReusesOwnerLabel",
    "TestSequencesSQLKeysEveryDependLookup","TestSequencesSQLMatchesLegacyQuery",
    "TestSequencesSQLMatchesLegacyQueryWithoutPrivileges"] |
    all(.[]; . as $name | $ok | index($name) != null)) and
  all(.[]; .Action!="skip" and .Action!="fail")' "$out/firstlook.jsonl" >/dev/null || status=1
if [[ $pg != 17 ]]; then exit "$status"; fi
tags=perfgate
base=85d8b9b2b58a6c2bf4f43172e321cbbc33ccce54
git merge-base --is-ancestor "$base" HEAD
prior=internal/firstlookprior
test ! -e "$prior"
mkdir "$prior"
git -C .. archive "$base" sidecar/internal/firstlook | tar -xf - -C "$prior" --strip-components=3
test -s "$prior/catalog.go"
cmp "$prior/catalog.go" <(git show "$base:sidecar/internal/firstlook/catalog.go")
file=cmd/pg_sage_sidecar/measure_sequence_db_test.go
[[ ! -e $file && $pg = 17 ]]
cat >"$file" <<'GO'
//go:build perfgate

package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	newread "github.com/pg-sage/sidecar/internal/firstlook"
	oldread "github.com/pg-sage/sidecar/internal/firstlookprior"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/perfgate"
)

func TestMeasureSequenceCost(t *testing.T) {
	for i, arm := range "ABBABAAB" {
		t.Run(string(arm), func(t *testing.T) { measureSequenceTrial(t, i, arm) })
	}
}

func measureSequenceTrial(t *testing.T, round int, arm rune) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dsn := testdb.CreateDatabase(t, "seqcost")
	harness := perfHarnessPool(t, dsn)
	if err := perfgate.Prepare(ctx, harness); err != nil {
		t.Fatal(err)
	}
	if err := schema.Bootstrap(ctx, harness); err != nil {
		t.Fatal(err)
	}
	if err := perfgate.BuildCatalog(ctx, harness, perfgate.LargeScale()); err != nil {
		t.Fatal(err)
	}
	monitored, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer monitored.Close()
	before := userSeqScans(t, ctx, harness)
	start := time.Now()
	labels, items, relations := measureSequenceRead(t, ctx, monitored, arm)
	wall := time.Since(start)
	if relations < firstLookMinRelation || wall > firstLookLargeBudget {
		t.Fatal(wall, relations)
	}
	if err := testdb.FlushIdleSessions(ctx, monitored); err != nil {
		t.Fatal(err)
	}
	if userSeqScans(t, ctx, harness) != before {
		t.Fatal("user table scan")
	}
	if labels["sequence_runway"] == "" {
		t.Fatalf("missing sequence status: %v", labels)
	}
	for k, v := range labels {
		if v == string(newread.CheckDegraded) {
			t.Errorf("degraded %s", k)
		}
	}
	t.Logf("COST %d %c %d %d %d %s", round, arm, wall.Microseconds(), relations, items,
		labels["sequence_runway"])
	recordSequenceCosts(t, ctx, harness, round, arm)
}

func recordSequenceCosts(t *testing.T, ctx context.Context, h *pgxpool.Pool, round int, arm rune) {
	const sql = `WITH samples AS (
        SELECT CASE WHEN query ILIKE '%pg_sequence_last_value%' THEN 'values'
          WHEN query ILIKE '%counter_input%' THEN 'bindings'
          WHEN query ILIKE '%pg_sequence%' THEN 'metadata'
          ELSE 'other' END kind,
          calls,rows,total_exec_time,max_exec_time
        FROM pg_stat_statements
        WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
          AND query LIKE '%pg_sage first_look%'
    ) SELECT kind,sum(calls)::bigint,sum(rows)::bigint,sum(total_exec_time),max(max_exec_time)
      FROM samples GROUP BY 1 ORDER BY 1`
	rows, err := h.Query(ctx, sql)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var kind string
		var calls, count int64
		var sum, peak float64
		if err := rows.Scan(&kind, &calls, &count, &sum, &peak); err != nil {
			t.Fatal(err)
		}
		if kind == "values" && count >= 5000 {
			found = true
		}
		t.Logf("QUERY %d %c %s %d %d %.3f %.3f", round, arm, kind, calls, count, sum, peak)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("sequence statistics missing")
	}
}

func measureSequenceRead(t *testing.T, ctx context.Context, monitored *pgxpool.Pool,
	arm rune) (map[string]string, int, int) {
	t.Helper()
	labels := make(map[string]string)
	var items, relations int
	if arm == 'A' {
		r, e := oldread.Run(ctx, monitored,
			oldread.Options{Database: "perf", Provider: "self-managed"})
		if e != nil {
			t.Fatal(e)
		}
		items, relations = len(r.Items), r.Relations
		for _, c := range r.Checks {
			labels[c.Rule] = string(c.Status)
		}
	} else {
		r, e := newread.Run(ctx, monitored,
			newread.Options{Database: "perf", Provider: "self-managed"})
		if e != nil {
			t.Fatal(e)
		}
		items, relations = len(r.Items), r.Relations
		for _, c := range r.Checks {
			labels[c.Rule] = string(c.Status)
		}
	}
	return labels, items, relations
}
GO
run_program ./cmd/pg_sage_sidecar seqcost -run '^TestMeasureSequenceCost$'
jq -r 'select(.Action=="output" and (.Output|test("COST |QUERY "))) | .Output' \
  "$RUNNER_TEMP/seqcost.jsonl" | sed -E 's/^.*(COST |QUERY )/\1/' |
  grep -E '^(COST|QUERY) [0-7] [AB] ' || status=1
jq -es '([.[]|select(.Action=="pass" and .Test!=null)]|length)==9
  and all(.[]; .Action!="skip" and .Action!="fail")' "$out/seqcost.jsonl" >/dev/null || status=1
exit "$status"
