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
for port in 56051 56052 56053; do
  guard "$port"
  opt=()
  if [[ $port = 56053 ]]; then opt=(-c pg_stat_statements.max=500); fi
  id=$(docker run --pull=never --rm -d --name "$run-$port" --label "astra.owner=$run" \
    --tmpfs "$data:rw,size=1536m,mode=1777" --shm-size=256m \
    -p "127.0.0.1:$port:5432" -e POSTGRES_HOST_AUTH_METHOD=trust "$run" "${opt[@]}")
  names+=("$id")
  [[ $(docker port "$id" 5432/tcp) == "127.0.0.1:$port" ]]
  if [[ $port != 56053 ]]; then
    bash scripts/ci/verify-test-postgres.sh "$id" "$pg"
  else
    # A separate low-capacity fixture. Both standard servers must pass the CI check.
    ready="SELECT current_setting('server_version_num')::int/10000,"
    ready+="current_setting('pg_stat_statements.max')"
    for wait in {1..60}; do
      if docker exec "$id" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
      sleep 1
    done
    [[ $(docker exec "$id" psql -XqAtU postgres -c "$ready") == "$pg|500" ]]
  fi
  docker exec "$id" psql -XqAtU postgres -c 'SELECT system_identifier FROM pg_control_system()'
done
url=postgres://postgres@127.0.0.1
export SAGE_TEST_DATABASE_URL="$url:56053/postgres?sslmode=disable"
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
file=internal/collector/cache_pressure_db_test.go
[[ ! -e $file ]]
cat >"$file" <<'GO'
package collector

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	pressureSeed = "max(v) FROM text_w"
	pressureNew  = "v > $1 AND id > $2"
)

type pressureState struct {
	capacity          int
	dealloc, reset    int64
	seed, byID, added bool
}

type pressureFixture struct {
	pool, sage *pgxpool.Pool
	collector  *Collector
	exclusive  bool
	id         int64
	before     pressureState
}

func checkPressure(t *testing.T, ok bool) {
	t.Helper()
	if !ok {
		t.Logf("CACHE_RESULT ok=%t", ok)
		t.FailNow()
	}
}

// Track both the stored text and the original queryid. Losing text alone is insufficient.
func (p *pressureFixture) read(t *testing.T, ctx context.Context) pressureState {
	var s pressureState
	err := p.pool.QueryRow(ctx, `
        SELECT current_setting('pg_stat_statements.max')::int, dealloc,
               coalesce(extract(epoch FROM stats_reset) * 1000000, 0)::bigint,
               m.seed, m.by_id, m.added
          FROM pg_stat_statements_info CROSS JOIN (
              SELECT count(*) FILTER (WHERE strpos(query, $1) > 0) > 0 AS seed,
                     count(*) FILTER (WHERE queryid = $2) > 0 AS by_id,
                     count(*) FILTER (WHERE strpos(query, $3) > 0) > 0 AS added
                FROM pg_stat_statements
               WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
          ) AS m`, pressureSeed, p.id, pressureNew).Scan(
		&s.capacity, &s.dealloc, &s.reset, &s.seed, &s.byID, &s.added)
	checkPressure(t, err == nil)
	return s
}

// The original fixture has no history schema. Persistence happens after publication.
func (p *pressureFixture) cycle(t *testing.T, ctx context.Context, n int) {
	old := p.collector.LatestSnapshot()
	err := p.collector.cycle(ctx, &fakeTicker{})
	latest, previous := p.collector.SnapshotPair()
	fresh := latest != nil && latest != old && latest.Available("queries") &&
		latest.Queries != nil
	seeded := fresh && hasQueryText(latest.Queries, pressureSeed)
	prior := previous != nil && hasQueryText(previous.Queries, pressureSeed)
	persist := err != nil && strings.HasPrefix(err.Error(), "persist snapshot: ")
	t.Logf("CACHE_RESULT exclusive=%t cycle=%d fresh=%t "+
		"latest_seed=%t prior_seed=%t persist_err=%t",
		p.exclusive, n, fresh, seeded, prior, persist)
	checkPressure(t, (err == nil || persist) && fresh && previous == old && prior == (n > 1))
	checkPressure(t, seeded == (n < 3 || p.exclusive))
}

func (p *pressureFixture) prepare(t *testing.T, ctx context.Context) {
	seedTextWorkload(t, p.pool)
	p.id = queryIDOf(t, ctx, p.pool, pressureSeed)
	p.sage = taggedPool(t, ctx, p.pool)
	p.collector = New(p.sage, testConfig(), serverVersion(t, p.pool), noopLog)
	p.cycle(t, ctx, 1)
	p.cycle(t, ctx, 2)
	p.before = p.read(t, ctx)
	s := p.before
	t.Logf("CACHE_RESULT exclusive=%t max=%d before=%d seed=%t by_id=%t new=%t",
		p.exclusive, s.capacity, s.dealloc, s.seed, s.byID, s.added)
	checkPressure(t, p.id != 0 && s.seed && s.byID && !s.added)
}

// Vary output width like runCompetitors, serially. Stop just after an eviction to leave
// room for the cache probe. No reset or artificial modification of the measured rows.
func (p *pressureFixture) evict(t *testing.T, ctx context.Context, load *pgxpool.Pool) {
	for i := 1; i <= 1000; i++ {
		sql := "SELECT 1" + strings.Repeat(",1", i)
		for range 2 {
			_, err := load.Exec(ctx, sql)
			checkPressure(t, err == nil)
		}
		if i%4 == 0 {
			s := p.read(t, ctx)
			if !s.seed && !s.byID && s.dealloc > p.before.dealloc {
				t.Logf("CACHE_RESULT shapes=%d lost=%t", i, true)
				return
			}
		}
	}
	t.Logf("CACHE_RESULT shapes=%d lost=%t", 1000, false)
	t.FailNow()
}

// Repeat the original attempt on exactly the same database, including the cycle-four SQL.
func (p *pressureFixture) attempt(t *testing.T, ctx context.Context, retry bool) {
	c := warmCollector(t, ctx, p.sage, 5000, false)
	base := textReads(t, ctx, p.pool)
	qs := textCycle(t, ctx, c)
	seeded := hasQueryText(qs, pressureSeed)
	known := hasQueryText(qs, pressureNew)
	first := textReads(t, ctx, p.pool) - base
	textCycle(t, ctx, c)
	textCycle(t, ctx, c)
	steady := textReads(t, ctx, p.pool) - base
	_, err := p.pool.Exec(ctx, "SELECT count(*) FROM text_w WHERE v > 'f' AND id > 10")
	checkPressure(t, err == nil)
	visible := hasQueryText(textCycle(t, ctx, c), pressureNew)
	total := textReads(t, ctx, p.pool) - base
	t.Logf("CACHE_RESULT exclusive=%t retry=%t seed=%t known=%t visible=%t first=%d "+
		"steady=%d total=%d", p.exclusive, retry, seeded, known, visible,
		first, steady, total)
	checkPressure(t, seeded == p.exclusive && known == retry && visible)
	checkPressure(t, first == 1 && steady == 1)
	checkPressure(t, (!retry && total == 2) || (retry && total == 1))
}

func (p *pressureFixture) measure(t *testing.T, ctx context.Context) {
	s := p.read(t, ctx)
	unchanged := s.reset == p.before.reset
	t.Logf("CACHE_RESULT exclusive=%t after=%d same_reset=%t seed=%t by_id=%t new=%t",
		p.exclusive, s.dealloc, unchanged, s.seed, s.byID, s.added)
	checkPressure(t, unchanged && s.seed == p.exclusive && s.byID == p.exclusive && !s.added)
	advanced := s.dealloc > p.before.dealloc
	checkPressure(t, s.dealloc >= p.before.dealloc && advanced != p.exclusive)
	p.attempt(t, ctx, false)
	if !p.exclusive {
		state := p.read(t, ctx)
		t.Logf("CACHE_RESULT pre_retry_new=%t pre_retry_dealloc=%d",
			state.added, state.dealloc)
		checkPressure(t, state.added && !state.byID && state.reset == s.reset)
		checkPressure(t, state.dealloc == s.dealloc)
		p.attempt(t, ctx, true)
	}
	end := p.read(t, ctx)
	t.Logf("CACHE_RESULT exclusive=%t end=%d new=%t", p.exclusive, end.dealloc, end.added)
	checkPressure(t, end.added && end.dealloc == s.dealloc && end.reset == s.reset)
	p.cycle(t, ctx, 3)
}

func TestCachePressureSharedAndExclusive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	load := textTestDB(t, ctx)
	shared := pressureFixture{pool: textTestDB(t, ctx)}
	isolated := pressureFixture{exclusive: true, pool: exclusiveTextTestDB(t, "cache control")}
	target := shared.pool.Config().ConnConfig.Database
	checkPressure(t, load.Config().ConnConfig.Database != target)
	shared.prepare(t, ctx)
	isolated.prepare(t, ctx)
	checkPressure(t, shared.before.capacity == 500 && isolated.before.capacity > 500)
	shared.evict(t, ctx, load)
	shared.measure(t, ctx)
	isolated.measure(t, ctx)
}
GO
checks='TestCachePressureSharedAndExclusive|TestCollectQueries_TextReadsFollowTheCache'
checks+='|TestLatestSnapshot_ReadersDuringCycles'
run_program ./internal/collector collector -race -run "^($checks)$"
jq -r 'select(.Action=="output" and (.Output|contains("CACHE_RESULT "))) | .Output' \
  "$RUNNER_TEMP/collector.jsonl" | sed -E 's/^.*CACHE_RESULT /CACHE_RESULT /' |
  grep '^CACHE_RESULT ' || status=1
jq -es 'any(.[]; .Action=="pass" and .Test=="TestCachePressureSharedAndExclusive")
  and any(.[]; .Action=="pass" and .Test=="TestLatestSnapshot_ReadersDuringCycles")
  and any(.[]; .Action=="pass" and .Test=="TestCollectQueries_TextReadsFollowTheCache")
  and all(.[]; .Action!="skip" and .Action!="fail")' "$out/collector.jsonl" >/dev/null || status=1
exit "$status"
