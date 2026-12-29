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

test('selected PRs require seven named PG19 checks and keep six weighted PG17 shards', () => {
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
    ['collector', 'TestCollectSubscriptions_NoneIsEmptyNotNil'],
    ['collector', 'TestPG19SettingsCatalog'],
    ['optimizer', 'TestSkipScanDB_PG18DropsTheServedCandidate'],
  ]) {
    assert.ok(policy[0].includes(name), 'missing -run test ' + name);
    assert.ok(policy[1].includes("-require 'internal/" + pkg + ' ' + name + "'"), name);
  }
});

// Read the actual commands without counting comments or another job as evidence.
// There is no shared mutable state or server access in these source checks.
const commands = text => text.replace(/^\s*#.*$/gm, '').replace(/\\\n\s*/g, ' ');
const integration = commands(job(ci, 'integration-matrix'));
const local = commands(read('scripts/ci/local-linux-suite.sh'));
const e2e = 'go test ./e2e -cover -tags=e2e -count=1 -timeout 900s -json';

test('each PG19 PR pass requirement names a test in the anchored selection', () => {
  const run = step(commands(job(pr, 'pg19')), 'go test ');
  const names = [...run.matchAll(/tests\+?='([^']+)'/g)].map(m => m[1]).join('').split('|');
  const required = [...run.matchAll(/-require 'internal\/(?:collector|optimizer) (\w+)'/g)];
  assert.equal(new Set(names).size, 7);
  assert.deepEqual(names.sort(), required.map(m => m[1]).sort());
  assert.ok(run.includes('-run "^($tests)$"'));
  assert.match(run, /> \.\.\/pg19\.json \|\| status=\$\?.*< \.\.\/pg19\.json exit "\$status"/);
});

test('PG19 executes the tagged PG17 journey suite between integration and cleanup', () => {
  const label = 'name: Sidecar end-to-end tests';
  const tagged = step(integration, label);
  assert.ok(step(job(ci, 'test'), label).includes(e2e));
  assert.ok(tagged.includes("if: steps.promote.outputs.skip != 'true' && matrix.pg == '19'"));
  assert.ok(tagged.includes('working-directory: sidecar'));
  assert.ok(tagged.includes(e2e + ' > ../e2e.json || status=$?'));
  assert.ok(tagged.includes('if [ "$status" -eq 1 ]; then status=0'));
  assert.match(tagged, /go-test-retry\.mjs \.\.\/e2e\.json .* -tags=e2e -timeout 900s/);
  assert.ok(tagged.trimEnd().endsWith('|| status=$? fi exit $status'));
  const order = ['go test ./... -race', label, 'name: Skip budget', 'name: Coverage floors',
    pair + 'stop'].map(s => integration.indexOf(s));
  assert.ok(order.every((n, i) => n >= 0 && (!i || n > order[i - 1])), order.join(','));
  assert.doesNotMatch(integration, /continue-on-error:| -skip\b/);
});

test('PG19 coverage is a required verdict on its own integration stream even on failure', () => {
  const name = 'name: Coverage floors';
  const floor = step(integration, name);
  assert.ok(floor.includes("!cancelled() && steps.promote.outputs.skip != 'true'"));
  assert.ok(floor.includes("&& matrix.pg == '19'"));
  assert.match(floor, /working-directory: sidecar shell: bash run: go run \.\/cmd\/covfloor /);
  assert.equal(floor.split('run: ')[1].trim(), 'go run ./cmd/covfloor < ../integration.json');
  assert.ok(step(job(ci, 'test'), name).includes('go run ./cmd/covfloor < ../unit.json'));
});

test('PG19 skip budget requires live journeys and both full streams', () => {
  const budget = step(integration, 'name: Skip budget');
  assert.ok(budget.includes("!cancelled() && steps.promote.outputs.skip != 'true'"));
  assert.ok(budget.includes('shell: bash'));
  assert.ok(budget.includes('reports=(../integration.json)'));
  assert.ok(budget.includes("if [[ '${{ matrix.pg }}' == 19 ]]; then reports+=(../e2e.json)"));
  assert.ok(budget.includes('cat "${reports[@]}" | go run ./cmd/skipbudget -pg ${{ matrix.pg }}'));
  for (const run of [budget, local.replace(/\s+/g, ' ')]) {
    assert.ok(run.includes('for name in TestDocumentedQuickStart TestFirstLookWithinAMinute; do'));
    assert.ok(run.includes('gate+=(-require "e2e $name")'));
    assert.ok(run.includes('"${gate[@]}"'));
    assert.ok(run.includes("-require 'internal/alerting TestEvaluate_.*'"));
    assert.ok(run.includes("-require 'internal/notify TestPhase2_"));
  }
  assert.doesNotMatch(budget, /-stale=off|\|\| true/);
});

test('the local runner checks both majors and keeps package scope and failure statuses', () => {
  assert.ok(local.includes("readonly E2E_CMD='" + e2e + "'"));
  const major = local.split('run_major() {')[1].split('\n}')[0].replace(/\s+/g, ' ');
  const both = '[[ $m == 17 || $m == 19 ]]';
  assert.ok(major.includes('if ' + both + ' && [ -z "$PACKAGES" ]; then'));
  assert.ok(major.includes('go_test "$m" "$E2E_CMD" "$dir/e2e.json" || e2e=$?'));
  assert.ok(major.includes('[ "$e2e" -eq 0 ] || st=1 inputs+=("$dir/e2e.json") fi'));
  assert.ok(major.includes('skip_budget "$m" "${inputs[@]}" || st=1'));
  assert.ok(major.includes('if ' + both + '; then cov_floor "$m" || st=1 fi'));
  assert.ok(major.endsWith('return "$st"'));
  assert.ok(local.includes('if [[ $m == 19 && -z $PACKAGES ]]; then'));
  assert.ok(local.includes('[ -z "$PACKAGES" ] || gate=(-stale=off)'));
  assert.ok(local.includes('go run ./cmd/covfloor <"$OUT/pg$m/suite.json"'));
  const summary = commands(read('scripts/ci/local-linux-suite-summary.sh'));
  assert.ok(summary.includes('elif [[ $2 == 17 || $2 == 19 ]]; then'));
  assert.ok(summary.includes('PostgreSQL 17 and 19 also run the e2e step'));
});

test('the local summary names only the selected majors with full journeys', () => {
  const summary = commands(read('scripts/ci/local-linux-suite-summary.sh'));
  const plan = summary.split('pkgs=./...')[1].split('echo "**Command:')[0].replace(/\s+/g, ' ');
  const selected = pg => '" $* " == *" ' + pg + ' "*';
  assert.ok(plan.startsWith(' e2e= if [ -n "$scope" ] && [ "$scope" != all ]; then'));
  assert.ok(plan.includes('elif [[ ' + selected(17) + ' && ' + selected(19) + ' ]]; then ' +
    'e2e=" (PostgreSQL 17 and 19 also run the e2e step)"'));
  for (const major of [17, 19]) {
    assert.ok(plan.includes('elif [[ ' + selected(major) + ' ]]; then ' +
      'e2e=" (PostgreSQL ' + major + ' also runs the e2e step)"'));
  }
  assert.doesNotMatch(summary, /if \[ -z "\$e2e" \]/, 'a full PG14 run is not package scoped');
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
  const safetyRun = step(commands(safety), 'go test ./safety-bench');
  assert.ok(safetyRun.includes("-run '^TestAgentSafetyBench$'"));
  assert.ok(safetyRun.includes('bench-report.mjs safety'));
  const source = path => read('sidecar/' + path).replace(/\/\/.*$/gm, '');
  const check = source('safety-bench/bench_test.go');
  const testBody = check.split('func TestAgentSafetyBench(')[1].split('\n}')[0];
  assert.match(testBody, /\n\tcheckBaseline\(t, report, jsonPath\)/);
  assert.match(source('safety-bench/baseline.go'),
    /const BaselineFile = "testdata\/baseline.json"/);
  assert.match(check, /b, err := LoadBaseline\(BaselineFile\)[^]*?DiffBaseline\(report, b\)/);
  assert.match(check, /for _, line := range diff.Failures\(\) {\s+t.Errorf\(/);
  const bench = source('sre-bench/bench_test.go');
  for (const call of ['checkRuns', 'checkGates', 'checkCoverage']) {
    assert.ok(bench.includes('\n\t' + call + '(t, '), call);
  }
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
