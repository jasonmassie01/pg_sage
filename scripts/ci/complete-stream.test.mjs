// Each invocation handles one stream. Interleave workers to check per-package state.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, unlinkSync, rmdirSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { parseStream, retryFailures, triage } from './go-test-retry.mjs';

const row = (Action, Package, Test, Output) => JSON.stringify({ Action, Package, Test, Output });
const text = (...rows) => rows.flat().join('\n') + '\n';
const a = row('start', 'a');
const b = row('start', 'b');
const run = row('run', 'a', 'TestA');
const done = row('pass', 'a', 'TestA');
const end = row('pass', 'a');
const good = [a, run, done, end];
const bad = [a, run, row('fail', 'a', 'TestA'), row('output', 'a', '', 'FAIL\n'), row('fail', 'a')];
const inventory = 'a 1 0\nb 0 1\n';
const second = [b, row('run', 'b', 'TestB'), row('pass', 'b', 'TestB'), row('pass', 'b')];
const skip = [b, row('output', 'b', '', '?  b [no test files]\n'), row('skip', 'b')];

// Real Go 1.27 coverage stream. Drop only the named events, keeping the
// package start, PASS, coverage, ok line and package pass byte for byte.
const saved = new URL('../../sidecar/cmd/covfloor/testdata/go1.27-stream.json', import.meta.url);
const covered = 'github.com/pg-sage/sidecar/covered';
const full = readFileSync(saved, 'utf8').trimEnd().split(/\r?\n/)
  .filter(line => JSON.parse(line).Package === covered);
const empty = full.filter(line => !JSON.parse(line).Test);
const coveredList = covered + ' 1 0\n';

function successful(rows, inventory = 'a 1 0\n') {
  return triage(parseStream(text(rows)), { inventory, success: true }).blocked;
}

test('a package pass and coverage cannot stand in for all the lost test rows', () => {
  assert.deepEqual(successful(full, coveredList), []);
  assert.ok(empty.some(line => JSON.parse(line).Output?.includes('coverage: 66.7%')));
  assert.match(successful(empty, coveredList).join('\n'), /covered.*no test run/);
  assert.match(successful([a, end], 'a 0 1\n').join('\n'), /no test run/);
});

test('a stripped passing worker blocks retry without changing uninventoried reports', () => {
  const input = text(bad, empty);
  const first = triage(parseStream(input));
  assert.deepEqual(first.blocked, []);
  assert.deepEqual(first.rerun.map(group => group.pkg), ['a']);
  const result = retryFailures(input, { inventory: 'a 1 0\n' + coveredList },
    () => assert.fail('a retry would hide the stripped worker'));
  assert.match(result.blocked.join('\n'), /covered.*no test run/);
});

test('only the matching package summary can establish that no tests were runnable', () => {
  for (const output of ['testing: warning: no tests to run\n', '?   \ta\t[no test files]\n',
    'ok  \tb\t0.003s [no tests to run]\n', 'log: [no tests to run]\n']) {
    const reason = successful([a, row('output', 'a', '', output), end]);
    assert.match(reason.join('\n'), /no test run/, output);
  }
});

// Go 1.27.5 linux/amd64, go test -cover -count=1 -json ./... with one
// helper_test.go defining a helper and no runnable tests. All event fields retained.
test('a helper-only package is complete without claiming a single test pass', () => {
  const Package = 'local.invalid/outputfixture';
  const captured = [
    { Time: '2026-12-29T01:59:18.234156612Z', Action: 'start', Package },
    { Time: '2026-12-29T01:59:18.236611164Z', Action: 'output', Package,
      Output: 'testing: warning: no tests to run\n' },
    { Time: '2026-12-29T01:59:18.236762684Z', Action: 'output', Package,
      Output: 'PASS\n', OutputType: 'frame' },
    { Time: '2026-12-29T01:59:18.23677189Z', Action: 'output', Package,
      Output: 'coverage: 0.0% of statements\n' },
    { Time: '2026-12-29T01:59:18.238074528Z', Action: 'output', Package,
      Output: 'ok  \tlocal.invalid/outputfixture\t0.003s\tcoverage: 0.0% of statements ' +
        '[no tests to run]\n' },
    { Time: '2026-12-29T01:59:18.238112836Z', Action: 'pass', Package, Elapsed: 0.004 },
  ].map(event => JSON.stringify(event));
  const selection = Package + ' 1 0\n';
  const report = parseStream(text(captured));
  assert.equal(report.packages.get(Package).tests.size, 0);
  assert.deepEqual(triage(report, { inventory: selection, success: true }).blocked, []);
  const retry = retryFailures(text(bad, captured), { inventory: 'a 1 0\n' + selection },
    () => text(good));
  assert.deepEqual(retry.blocked, []);
  assert.deepEqual(retry.flaky.map(t => t.test), ['TestA']);
  const stripped = captured.filter(line => !line.includes('[no tests to run]'));
  assert.match(successful(stripped, selection).join('\n'), /no test run/);
});

test('complete reports allow interleaving, package skips without tests and real test skips', () => {
  const rows = [a, run, ...second, row('skip', 'a', 'TestA'), end];
  assert.deepEqual(successful(rows, inventory), []);
  assert.deepEqual(successful([...good, ...skip], 'b 0 0\r\na 1 0\r\n'), []);
  assert.deepEqual(successful([...good, b, row('pass', 'b')], 'a 1 0\nb 0 0\n'), []);
});

for (const [reason, rows, want] of [
  ['whole package missing', good, /missing.*\bb\b/i],
  ['inventory substitution', [...good, row('start', 'c'), row('pass', 'c')], /unexpected.*\bc\b/i],
  ['package with external tests skipped', [...good, ...skip], /skip.*test/i],
  ['test terminal without run', [a, done, end, ...second], /TestA.*run/],
  ['package terminal without start', [run, done, end, ...second], /start/],
  ['a late package start', [run, a, done, end, ...second], /start/],
  ['duplicate package start', [a, ...good, ...second], /start/],
  ['missing package result', [a, run, done, ...second], /never finished/],
  ['missing test result', [a, run, end, ...second], /TestA.*never finished/],
  ['child only', [a, row('run', 'a', 'TestA/c'), row('pass', 'a', 'TestA/c'),
    end, ...second], /TestA.*parent|parent.*TestA/],
  ['malformed JSON', ['{', ...good, ...second], /not go test/],
  ['failed package under exit zero', [...bad, ...second], /failed.*exit|exit.*fail/],
  ['invalid action', [a, row('unknown', 'a'), run, done, end, ...second], /event|action/],
]) {
  test('exit zero still rejects ' + reason, () => {
    assert.match(successful(rows, inventory).join('\n'), want);
  });
}

test('an omitted worker blocks even a quarantined failure and a passing retry', () => {
  for (const quarantine of [[], [{ pkg: 'a', test: 'TestA' }]]) {
    let calls = 0;
    const result = retryFailures(text(bad), { inventory, quarantine }, () => {
      calls++;
      return text(good);
    });
    assert.equal(calls, 0);
    assert.match(result.blocked.join('\n'), /missing.*\bb\b/i);
    assert.deepEqual(result.flaky, []);
  }
});

test('a terminal failure without a run cannot trigger a retry', () => {
  const input = text(a, bad.slice(2), second);
  const result = retryFailures(input, { inventory }, () => assert.fail('reran an orphan failure'));
  assert.match(result.blocked.join('\n'), /TestA.*run/);
});

test('another retry cannot cover an inconsistent child result', () => {
  const child = [row('run', 'a', 'TestA/c'), row('fail', 'a', 'TestA/c')];
  const failed = [row('run', 'a', 'TestB'), row('fail', 'a', 'TestB'), ...bad.slice(3)];
  for (const parent of [[run, ...child, done], [run, done, ...child], [...child, run, done]]) {
    const result = retryFailures(text(a, parent, failed), { inventory: 'a 1 0\n' },
      () => assert.fail('a successful rerun of TestB cannot prove TestA/c passed'));
    assert.match(result.blocked.join('\n'), /TestA\/c.*parent/);
  }
});

test('the retry CLI reads the same inventory even for a quarantined failure', () => {
  const dir = mkdtempSync(join(tmpdir(), 'inventory-'));
  const cli = fileURLToPath(new URL('./go-test-retry.mjs', import.meta.url));
  const args = [cli, 'report', '--packages', 'packages', '--quarantine', 'quarantine'];
  const check = () => spawnSync(process.execPath, args,
    { cwd: dir, encoding: 'utf8', env: { PATH: dir } });
  writeFileSync(join(dir, 'quarantine'), 'a TestA\n');
  writeFileSync(join(dir, 'packages'), inventory);
  writeFileSync(join(dir, 'report'), text(bad, second));
  try {
    const ok = check();
    assert.equal(ok.status, 0, ok.stderr);
    assert.match(ok.stdout, /1 quarantined/);
    writeFileSync(join(dir, 'report'), text(bad));
    const short = check();
    assert.equal(short.status, 1);
    assert.match(short.stdout, /missing package: b/);
  } finally {
    for (const file of ['report', 'packages', 'quarantine']) unlinkSync(join(dir, file));
    rmdirSync(dir);
  }
});

test('a retry must include only the selected package, its start, run and terminal passes', () => {
  for (const again of [[a, done, end], [run, done, end], [...good, ...second]]) {
    const result = retryFailures(text(bad, second), { inventory }, () => text(again));
    assert.deepEqual(result.failed.map(t => t.test), ['TestA']);
    assert.deepEqual(result.flaky, []);
  }
});

test('one complete failure can still retry, while empty or invalid inventories never can', () => {
  const report = text(bad, second);
  const result = retryFailures(report, { inventory, goFlags: ['-race'] }, (pkg, names, flags) => {
    assert.deepEqual([pkg, names, flags], ['a', ['TestA'], ['-race']]);
    return text(good);
  });
  assert.deepEqual(result.blocked, []);
  assert.deepEqual(result.flaky.map(t => t.test), ['TestA']);
  for (const broken of ['', ' ', inventory + 'b 0 0\n', 'a 1 0\nb -1 0\n', 'a 1 0\nb\n']) {
    const invalid = retryFailures(report, { inventory: broken }, () => assert.fail('retried'));
    assert.match(invalid.blocked.join('\n'), /inventory/);
  }
});

test('the success command rejects missing packages and unreadable inventory files', () => {
  const dir = mkdtempSync(join(tmpdir(), 'complete-stream-'));
  const cli = fileURLToPath(new URL('./go-test-stream.mjs', import.meta.url));
  const check = (file = 'packages') => spawnSync(process.execPath, [cli, 'report', file],
    { cwd: dir, encoding: 'utf8' });
  writeFileSync(join(dir, 'packages'), inventory);
  writeFileSync(join(dir, 'report'), text(good, second));
  try {
    const missing = check('unreadable');
    assert.ok(missing.status > 0);
    assert.match(missing.stderr, /unreadable/);
    const ok = check();
    assert.equal(ok.status, 0, ok.stderr);
    writeFileSync(join(dir, 'report'), text(good));
    const short = check();
    assert.equal(short.status, 1);
    assert.match(short.stderr, /missing.*\bb\b/i);
  } finally {
    unlinkSync(join(dir, 'report'));
    unlinkSync(join(dir, 'packages'));
    rmdirSync(dir);
  }
});

test('every full suite checks its own go list selection on exit zero and before reruns', () => {
  const source = readFileSync(new URL('../../.github/workflows/ci.yml', import.meta.url), 'utf8');
  const steps = source.replace(/\\\r?\n\s*/g, '').split(/\r?\n      - name: /);
  const counts = {};
  for (const step of steps) {
    const report = step.match(/> \.\.\/(unit|integration|standard|e2e)\.json \|\| status=\$\?/);
    if (!report) continue;
    const name = report[1];
    counts[name] = (counts[name] || 0) + 1;
    const race = name === 'unit' || name === 'integration';
    const flags = race ? '-race -tags=integration ' : name === 'e2e' ? '-tags=e2e ' : '';
    const format = "'{{.ImportPath}} {{len .TestGoFiles}} {{len .XTestGoFiles}}'";
    const scope = name === 'e2e' ? './e2e' : './...';
    const file = '../' + name;
    const list = 'go list ' + flags + '-f ' + format + ' ' + scope + ' > ' + file + '.packages';
    assert.ok(step.includes(list + ' || exit 1'), name);
    assert.ok(step.indexOf(list) < step.indexOf('go test '), name);
    const clean = 'node ../scripts/ci/go-test-stream.mjs ' + file + '.json ' + file + '.packages';
    assert.ok(step.indexOf(clean) > step.indexOf(report[0]), name);
    if (name !== 'standard') {
      assert.match(step, /if \[ "\$status" -eq 0 \]; then\s+node .*go-test-stream/);
      assert.ok(step.includes(clean + ' || exit 1'), name);
      const retry = step.split('if [ "$status" -eq 1 ]; then')[1];
      assert.ok(retry.includes('--packages ' + file + '.packages'), name);
    } else {
      assert.ok(step.includes(clean + ' || status=1'));
    }
  }
  assert.deepEqual(counts, { standard: 1, unit: 1, integration: 1, e2e: 2 });
});
