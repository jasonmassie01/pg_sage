// Read-only contracts. Runtime failure and concurrency checks live in pg19-servers.test.mjs.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const read = file => readFileSync(new URL('../../' + file, import.meta.url), 'utf8')
  .replaceAll('\r\n', '\n');
const workflow = name => read('.github/workflows/' + name + '.yml');
const pr = workflow('pr');
const ci = workflow('ci');
const pair = 'node scripts/ci/pg19/servers.mjs ';
const full = ['integration-matrix', 'bench', 'safety-bench'];

function job(text, label) {
  const body = text.split('\n  ' + label + ':\n')[1];
  assert.ok(body, label + ' is missing');
  return body.split(/\n  [a-z0-9-]+:\n/)[0];
}

function step(text, command) {
  const steps = text.split('\n      - ').slice(1).filter(st => st.includes(command));
  assert.equal(steps.length, 1, 'wanted one step for ' + command);
  return steps[0].replace(/\s+/g, ' ');
}

test('selected PRs require the five named PG19 checks and keep six weighted PG17 shards', () => {
  assert.ok(job(pr, 'changes').includes('pg19: $' + '{{ steps.paths.outputs.pg19 }}'));
  assert.match(job(pr, 'gate'), /needs: \[.*\bgo, pg19, app,/);
  const go = job(pr, 'go');
  assert.match(go, /shard: \[1, 2, 3, 4, 5, 6\]/);
  assert.match(go, /go-shards.mjs --shards 6/);
  const focused = job(pr, 'pg19');
  assert.match(focused, /if: needs.changes.outputs.pg19 == 'true'/);
  assert.doesNotMatch(focused, /: write\b|secrets\.|upload-artifact|services:|continue-on-error/);
  assert.match(focused, /permissions:\n      contents: read/);
  const run = step(focused, 'go test ');
  for (const flag of ['-tags=integration', '-cover', '-count=1', '-timeout', '-json',
    'go run ./cmd/skipbudget -pg 19 -stale=off']) assert.ok(run.includes(flag), flag);
  assert.match(run, /go test .*\.\/internal\/collector .*\.\/internal\/optimizer/);
  const policy = run.split('go run ./cmd/skipbudget');
  for (const [pkg, name] of [
    ['collector', 'TestCapabilities_IOGateFollowsLiveVersion'],
    ['collector', 'TestCollectSystem_CheckpointSplitFromServer'],
    ['collector', 'TestPG19SubscriptionProjection'],
    ['collector', 'TestSignalPG19SubscriptionIdentityProjection'],
    ['optimizer', 'TestSkipScanDB_PG18DropsTheServedCandidate'],
  ]) {
    assert.ok(policy[0].includes(name), 'missing -run test ' + name);
    assert.ok(policy[1].includes("-require 'internal/" + pkg + ' ' + name + "'"), name);
  }
});

test('only the appropriate server pair starts before tests and cleanup runs on failure', () => {
  for (const name of ['pg19', ...full]) {
    const body = job(name === 'pg19' ? pr : ci, name);
    assert.match(body, /SAGE_TEST_DATABASE_URL: .*127\.0\.0\.1:5432\//);
    assert.match(body, /SAGE_TEST_EXCLUSIVE_URL: .*127\.0\.0\.1:5433\//);
    const start = step(body, pair + 'start');
    const stop = step(body, pair + 'stop');
    assert.ok(start.startsWith('name: Start and verify PostgreSQL 19 id: pg19 '));
    assert.ok(stop.startsWith('name: Remove PostgreSQL 19 '));
    assert.match(stop, /always\(\).*steps.pg19.outputs.pair != ''/);
    assert.match(stop, /PG19_PAIR: \$\{\{ steps.pg19.outputs.pair \}\}/);
    assert.ok(body.indexOf(pair + 'start') < body.indexOf('go test '), name);
    assert.ok(body.indexOf('go test ') < body.indexOf(pair + 'stop'), name);
    if (name === 'pg19') continue;
    const legacy = step(body, 'verify-test-postgres.sh');
    assert.equal(legacy.match(/verify-test-postgres.sh/g)?.length, 2);
    assert.match(legacy, /matrix.pg != '19'/);
    assert.match(start, /matrix.pg == '19'/);
    assert.match(stop, /matrix.pg == '19'/);
    if (name === 'integration-matrix') {
      for (const action of [start, stop, legacy]) {
        assert.match(action, /steps.promote.outputs.skip != 'true'/);
      }
      assert.match(body, /pg: \["14", "15", "16", "18", "19"\]/);
      assert.match(body, /--job 'integration-matrix \(\$\{\{ matrix.pg \}\}\)'/);
    } else {
      assert.match(body, /pg: \["14", "15", "16", "17", "18", "19"\]/);
    }
  }
});

test('PG19 keeps immutable upstream separate from every legacy r2 mirror', () => {
  const digest = '982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837';
  const recipe = read('scripts/ci/pg19/Dockerfile');
  const image = 'FROM pgvector/pgvector:pg19@sha256:' + digest;
  assert.deepEqual(recipe.split('\n').filter(l => /^FROM /i.test(l)), [image]);
  for (const pkg of ['hypopg', 'pg-hint-plan', 'pgaudit']) {
    assert.ok(recipe.includes('postgresql-19-' + pkg));
  }
  for (const line of read('scripts/ci/images/Dockerfile.pg').split('\n')) {
    if (/^(COPY |RUN cat )/.test(line)) assert.ok(recipe.includes(line), line);
  }
  assert.doesNotMatch(recipe, /\bARG\b|\bADD\b/);
  const mirror = workflow('mirror-ci-images');
  assert.deepEqual([...mirror.matchAll(/- pg: "(\d+)"/g)].map(m => m[1]),
    ['14', '15', '16', '17', '18']);
  assert.doesNotMatch(mirror, /scripts\/ci\/pg19|pg19\b/);
  assert.match(mirror, /REVISION: r2/);
  for (const name of full) {
    const body = job(ci, name).replace(/\s+/g, ' ');
    const ref = "image: $" + "{{ matrix.pg != '19' && format( " +
      "'ghcr.io/jasonmassie01/pg_sage-ci-pgvector:0.8.2-pg{0}-r2', matrix.pg) || '' }}";
    assert.equal(body.split(ref).length - 1, 2, 'both services in ' + name);
    assert.doesNotMatch(body, /pgvector\/pgvector|docker login|docker push|: write\b/);
  }
});

test('every new PG19 leg requires the full incident manifest and existing safety baseline', () => {
  const incident = job(ci, 'bench');
  const safety = job(ci, 'safety-bench');
  const benchName = 'name: bench ($' + '{{ matrix.pg }}, $' + '{{ matrix.shard.name }})';
  assert.ok(incident.includes(benchName));
  assert.ok(safety.includes('name: safety-bench ($' + '{{ matrix.pg }})'));
  assert.match(incident, /matrix\.pg == '19' && 'testdata\/ci-expected\.json'/);
  assert.match(incident, /SAGE_BENCH_MIN_RUNS_PER_FAMILY: .*matrix\.pg == 17/);
  assert.match(safety, /safety-bench\/testdata\/baseline.json/);
  const { majors } = JSON.parse(read('sidecar/sre-bench/testdata/ci-expected.json'));
  assert.deepEqual(Object.keys(majors), ['14', '15', '16', '17', '18', '19']);
  assert.deepEqual(majors[19].expected, majors[18].expected);
  assert.deepEqual(Object.keys(majors[19].allowed_skips), ['wal-archiver-failure']);
  assert.match(majors[19].allowed_skips['wal-archiver-failure'], /archive_mode is off/);
});

test('raw bench uploads are PG17 signing inputs only and never on a PR', () => {
  for (const [name, command] of [['bench', 'TestPGIncidentBench'],
    ['safety-bench', 'TestAgentSafetyBench']]) {
    const body = job(ci, name);
    const verify = step(body, command);
    assert.match(verify, /node \.\.\/scripts\/ci\/bench-report\.mjs/);
    const upload = step(body, 'actions/upload-artifact');
    assert.match(upload, /if: .*success\(\) && github.event_name == 'push' && matrix.pg == '17'/);
    assert.ok(upload.includes("&& (github.ref == 'refs/heads/master' || " +
      "startsWith(github.ref, 'refs/tags/v'))"));
    assert.match(upload, /if-no-files-found: error/);
    assert.ok(body.indexOf('bench-report.mjs') < body.indexOf(pair + 'stop'));
  }
  assert.match(step(job(ci, 'perfgate'), 'actions/upload-artifact'),
    /if: .*github\.event_name != 'pull_request'/);
  assert.match(job(ci, 'bench-sign'), /pattern: pgincidentbench-pg17-\*/);
  assert.match(job(ci, 'safety-bench-sign'), /name: agentsafetybench-pg17\b/);
});

test('the local suite and browser fixture never resolve PG19 to a public mirror', () => {
  const suite = read('scripts/ci/local-linux-suite-server.sh');
  const fixture = read('scripts/ci/full-surface-fixture.sh');
  assert.match(fixture, /--pull=never/);
  assert.match(suite, /--pull=never/);
  assert.match(suite, /\/var\/lib\/postgresql\/19\/docker/);
  for (const body of [suite, fixture]) {
    assert.match(body, /pg19\/verify-vector\.sh/);
    assert.match(body, /verify-test-postgres\.sh/);
  }
  assert.match(suite, /exclusive-pg19/);
  assert.match(pr, /bash scripts\/ci\/pg19-local-test\.sh/);
});
