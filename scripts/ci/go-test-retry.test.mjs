// Tests for go-test-retry.mjs. Run: node --test scripts/ci/
// No concurrent access tests: the script reads one report, runs its reruns
// one after another and keeps no state between runs.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  chmodSync, copyFileSync, existsSync, mkdtempSync, readFileSync, unlinkSync, writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { judgeRerun, parseArgs, parseQuarantine, parseStream, retryFailures, triage }
  from './go-test-retry.mjs';

const script = fileURLToPath(new URL('./go-test-retry.mjs', import.meta.url));
const pkgA = 'github.com/pg-sage/sidecar/internal/a';
const pkgB = 'github.com/pg-sage/sidecar/internal/b';

const ev = (Action, Package, Test, Output) => JSON.stringify(
  { Action, Package, ...(Test ? { Test } : {}), ...(Output ? { Output } : {}) });

// oneTest is the events of one finished test.
function oneTest(pkg, name, action, ...output) {
  return [ev('run', pkg, name), ...output.map((o) => ev('output', pkg, name, `${o}\n`)),
    ev(action, pkg, name)];
}

// failedPackage ends a package the way the test binary does after an
// ordinary failure: its own FAIL line, then go test's.
function failedPackage(pkg, ...tests) {
  return [...tests.flat(), ev('output', pkg, '', 'FAIL\n'),
    ev('output', pkg, '', `FAIL\t${pkg}\t1.0s\n`), ev('fail', pkg)];
}

const passedPackage = (pkg, ...tests) => [...tests.flat(), ev('pass', pkg)];
const text = (...lines) => `${lines.flat().join('\n')}\n`;

// rerunWith answers each rerun from a map of "pkg Test" to its action.
function rerunWith(actions, calls = []) {
  return (pkg, tests, goFlags) => {
    calls.push({ pkg, tests, goFlags });
    const events = tests.flatMap((t) => {
      const action = actions[`${pkg} ${t}`];
      return action ? oneTest(pkg, t, action) : [];
    });
    const bad = tests.some((t) => actions[`${pkg} ${t}`] === 'fail');
    return text(events, ev(bad ? 'fail' : 'pass', pkg));
  };
}

const flakyReport = text(
  failedPackage(pkgA, oneTest(pkgA, 'TestSteady', 'pass'),
    oneTest(pkgA, 'TestFlaky', 'fail', '    a_test.go:9: plan was a Seq Scan')),
  passedPackage(pkgB, oneTest(pkgB, 'TestOther', 'pass')));

test('happy path: a test that fails once and passes on the rerun is flaky', () => {
  const calls = [];
  const result = retryFailures(flakyReport, { goFlags: ['-race'] },
    rerunWith({ [`${pkgA} TestFlaky`]: 'pass' }, calls));
  assert.deepEqual(calls, [{ pkg: pkgA, tests: ['TestFlaky'], goFlags: ['-race'] }]);
  assert.deepEqual(result.flaky.map((t) => t.test), ['TestFlaky']);
  assert.deepEqual([result.failed, result.blocked, result.quarantined], [[], [], []]);
  assert.match(result.flaky[0].excerpt, /plan was a Seq Scan/);
});

test('a test that fails on the rerun too is a failure', () => {
  const result = retryFailures(flakyReport, {}, rerunWith({ [`${pkgA} TestFlaky`]: 'fail' }));
  assert.deepEqual(result.flaky, []);
  assert.deepEqual(result.failed.map((t) => [t.test, t.rerun]), [['TestFlaky', 'fail']]);
});

test('a skip or a missing result on the rerun is not a pass', () => {
  for (const [actions, want] of [[{ [`${pkgA} TestFlaky`]: 'skip' }, 'skip'], [{}, 'no result']]) {
    const result = retryFailures(flakyReport, {}, rerunWith(actions));
    assert.deepEqual(result.failed.map((t) => t.rerun), [want]);
    assert.deepEqual(result.flaky, []);
  }
});

test('a rerun whose package fails passes no test', () => {
  const stream = parseStream(text(oneTest(pkgA, 'TestFlaky', 'pass'), ev('fail', pkgA)));
  assert.deepEqual(judgeRerun(stream, pkgA, ['TestFlaky']),
    { passed: [], failed: [{ test: 'TestFlaky', action: 'package failed' }] });
});

test('a rerun with a malformed line passes no test', () => {
  const stream = parseStream(text('not json', passedPackage(pkgA, oneTest(pkgA, 'TestFlaky', 'pass'))));
  assert.equal(judgeRerun(stream, pkgA, ['TestFlaky']).passed.length, 0);
});

test('a failed subtest reruns its top-level test once', () => {
  const report = text(failedPackage(pkgA, [ev('run', pkgA, 'TestParent'),
    ev('run', pkgA, 'TestParent/child'), ev('output', pkgA, 'TestParent/child', '    boom\n'),
    ev('fail', pkgA, 'TestParent/child'), ev('fail', pkgA, 'TestParent')]));
  const calls = [];
  const result = retryFailures(report, {}, (pkg, tests) => {
    calls.push({ pkg, tests });
    return text(passedPackage(pkg, ev('run', pkg, 'TestParent'),
      oneTest(pkg, 'TestParent/child', 'pass'), ev('pass', pkg, 'TestParent')));
  });
  assert.deepEqual(calls.map((c) => c.tests), [['TestParent']]);
  assert.match(result.flaky[0].excerpt, /boom/);
});

// Each of these leaves tests unrun or is itself the finding: no rerun.
const disorderly = {
  'a panic': [...oneTest(pkgA, 'TestFlaky', 'fail', 'panic: boom [recovered]'),
    ev('output', pkgA, '', `FAIL\t${pkgA}\t0.1s\n`), ev('fail', pkgA)],
  'a timeout': [ev('run', pkgA, 'TestFlaky'),
    ev('output', pkgA, 'TestFlaky', 'panic: test timed out after 40m0s\n'),
    ev('fail', pkgA, 'TestFlaky'), ev('fail', pkgA)],
  'a data race': failedPackage(pkgA, oneTest(pkgA, 'TestFlaky', 'fail', 'WARNING: DATA RACE',
    '    testing.go:1490: race detected during execution of test')),
  'a fatal error': failedPackage(pkgA,
    oneTest(pkgA, 'TestFlaky', 'fail', 'fatal error: all goroutines are asleep - deadlock!')),
  'never finished': failedPackage(pkgA, oneTest(pkgA, 'TestFlaky', 'fail'),
    [ev('run', pkgA, 'TestStillRunning')]),
  'did not print its own FAIL line': [...oneTest(pkgA, 'TestFlaky', 'fail'), ev('fail', pkgA)],
  'the build failed': [ev('output', pkgA, '', `FAIL\t${pkgA} [build failed]\n`),
    JSON.stringify({ Action: 'fail', Package: pkgA, FailedBuild: `${pkgA}.test` })],
  'without naming a failed test': failedPackage(pkgA, oneTest(pkgA, 'TestSteady', 'pass')),
};

for (const [reason, events] of Object.entries(disorderly)) {
  test(`no rerun when the package shows ${reason}`, () => {
    const calls = [];
    const result = retryFailures(text(events), {}, rerunWith({}, calls));
    assert.deepEqual(calls, []);
    assert.equal(result.blocked.length, 1);
    assert.ok(result.blocked[0].includes(reason), result.blocked[0]);
    assert.deepEqual(result.flaky, []);
  });
}

test('a disorderly package blocks the reruns of the other packages too', () => {
  const report = text(disorderly['a panic'],
    failedPackage(pkgB, oneTest(pkgB, 'TestFlaky', 'fail')));
  const calls = [];
  const result = retryFailures(report, {}, rerunWith({ [`${pkgB} TestFlaky`]: 'pass' }, calls));
  assert.deepEqual(calls, []);
  assert.equal(result.blocked.length, 1);
});

test('more failed tests than --max-tests is a broken change, not a flake', () => {
  const tests = ['TestA', 'TestB', 'TestC'].map((t) => oneTest(pkgA, t, 'fail'));
  const report = text(failedPackage(pkgA, ...tests));
  const plan = triage(parseStream(report), { maxTests: 2 });
  assert.match(plan.blocked[0], /3 tests failed, more than the 2/);
  assert.deepEqual(triage(parseStream(report), { maxTests: 3 }).blocked, []);
});

test('a Buffer report reads like its text, and long output keeps its tail', () => {
  const noisy = Array.from({ length: 450 }, (_, i) => `    line ${i}`);
  const report = text(failedPackage(pkgA, oneTest(pkgA, 'TestFlaky', 'fail', ...noisy)));
  for (const input of [report, Buffer.from(report), Buffer.from(report.trimEnd())]) {
    const plan = triage(parseStream(input));
    assert.deepEqual(plan.blocked, []);
    const [{ excerpt }] = plan.rerun[0].tests;
    assert.equal(excerpt.split('\n').length, 60);
    assert.ok(excerpt.endsWith('line 449') && !excerpt.includes('line 389\n'), excerpt.slice(-40));
  }
  assert.deepEqual(triage(parseStream(Buffer.alloc(0))).blocked, ['the report names no failed test']);
});

test('a report with a malformed line or no failed test is not rerun', () => {
  assert.match(triage(parseStream(`garbage\n${flakyReport}`)).blocked[0], /1 lines.*not go test/);
  const clean = text(passedPackage(pkgA, oneTest(pkgA, 'TestSteady', 'pass')));
  assert.deepEqual(triage(parseStream(clean)).blocked, ['the report names no failed test']);
  assert.deepEqual(triage(parseStream('')).blocked, ['the report names no failed test']);
});

test('a quarantined test may fail and is not rerun', () => {
  const quarantine = parseQuarantine('# header\n\ninternal/a TestFlaky  # issue 1\n');
  const calls = [];
  const result = retryFailures(flakyReport, { quarantine }, rerunWith({}, calls));
  assert.deepEqual(calls, []);
  assert.deepEqual(result.quarantined.map((t) => t.test), ['TestFlaky']);
  assert.deepEqual([result.failed, result.blocked], [[], []]);
});

test('quarantine matches the package and the test, and never a disorderly package', () => {
  const other = parseQuarantine('internal/b TestFlaky\nnal/a TestFlaky\ninternal/a TestSteady\n');
  assert.equal(triage(parseStream(flakyReport), { quarantine: other }).quarantined.length, 0);
  const quarantine = parseQuarantine('./internal/a TestFlaky');
  const plan = triage(parseStream(text(disorderly['a panic'])), { quarantine });
  assert.deepEqual([plan.quarantined.length, plan.blocked.length], [0, 1]);
});

test('parseQuarantine rejects a line that is not a package and a test', () => {
  assert.deepEqual(parseQuarantine(''), []);
  for (const bad of ['internal/a', 'internal/a TestX extra', 'internal/a notATest']) {
    assert.throws(() => parseQuarantine(bad), /quarantine line 1/);
  }
});

test('parseArgs reads the report, the options and the go test flags', () => {
  assert.deepEqual(parseArgs(['r.json', '--label', 'PG17', '--max-tests', '3', '--quarantine',
    'q', '--', '-race', '-tags=integration']), { report: 'r.json', label: 'PG17',
    quarantine: 'q', maxTests: 3, goFlags: ['-race', '-tags=integration'] });
  for (const bad of [[], ['a', 'b'], ['r.json', '--max-tests', '0'], ['r.json', '--label'],
    ['r.json', '--nope']]) {
    assert.throws(() => parseArgs(bad));
  }
});

// fakeGo puts a go on PATH that prints a canned rerun stream.
function fakeGo(dir, stream, ending = '') {
  if (process.platform === 'win32') {
    // spawnSync on Windows requires an executable. Run the fixture through
    // Node, which resolves "go test ..." to this directory's "test" file.
    const stop = ending === 'exit 2' ? 'process.exitCode = 2;' :
      ending ? "process.kill(process.pid, 'SIGTERM');" : '';
    writeFileSync(join(dir, 'test'), [
      "const fs = require('node:fs');",
      "const args = require('node:path').basename(process.argv[1]);",
      "fs.writeFileSync('args', [args, ...process.argv.slice(2)].join(' '));",
      'fs.writeSync(1, ' + JSON.stringify(stream) + ');',
      stop,
    ].join('\n'));
    copyFileSync(process.execPath, join(dir, 'go.exe'));
    return;
  }
  writeFileSync(join(dir, 'rerun.json'), stream);
  writeFileSync(join(dir, 'go'), `#!/bin/sh\necho "$@" > "${dir}/args"\ncat "${dir}/rerun.json"\n${ending}\n`);
  chmodSync(join(dir, 'go'), 0o755);
}

function runScript(dir, args, extraEnv = {}) {
  const binary = join(dir, 'go.exe');
  // Windows ignores POSIX scripts and resolves duplicate Path / PATH keys
  // case-insensitively. Never allow a fallback to the developer's Go.
  const path = process.platform === 'win32' ? dir : dir + delimiter + process.env.PATH;
  const env = { ...process.env };
  for (const key in env) if (key.toUpperCase() === 'PATH') delete env[key];
  try {
    return spawnSync(process.execPath, [script, ...args], { encoding: 'utf8', cwd: dir,
      env: { ...env, PATH: path, GITHUB_STEP_SUMMARY: join(dir, 'summary.md'), ...extraEnv } });
  } finally {
    if (existsSync(binary)) unlinkSync(binary);
  }
}

test('command line: a flaky test passes the step and is reported', () => {
  const dir = mkdtempSync(join(tmpdir(), 'go-test-retry-'));
  writeFileSync(join(dir, 'unit.json'), flakyReport);
  fakeGo(dir, text(passedPackage(pkgA, oneTest(pkgA, 'TestFlaky', 'pass', '--- PASS: TestFlaky'))));
  const res = runScript(dir, [join(dir, 'unit.json'), '--label', 'unit', '--', '-race']);
  assert.equal(res.status, 0, res.stdout + res.stderr);
  assert.match(res.stdout, /::warning title=unit: flaky test::.*internal\/a TestFlaky/);
  assert.match(res.stdout, /--- PASS: TestFlaky/);
  assert.equal(readFileSync(join(dir, 'args'), 'utf8').trim(),
    `test ${pkgA} -run ^(TestFlaky)$ -count=1 -json -race`);
  const summary = readFileSync(join(dir, 'summary.md'), 'utf8');
  assert.match(summary, /flaky \(passed on the rerun\) \| `.*internal\/a` \| `TestFlaky`/);
  assert.match(summary, /plan was a Seq Scan/);
});

test('command line: a test that fails twice fails the step', () => {
  const dir = mkdtempSync(join(tmpdir(), 'go-test-retry-'));
  writeFileSync(join(dir, 'unit.json'), flakyReport);
  fakeGo(dir, text(failedPackage(pkgA, oneTest(pkgA, 'TestFlaky', 'fail'))));
  const res = runScript(dir, [join(dir, 'unit.json')]);
  assert.equal(res.status, 1, res.stdout + res.stderr);
  assert.match(res.stdout, /::error title=go test: failed twice::.*TestFlaky \(rerun: fail\)/);
});

test('command line: bad usage and unreadable inputs exit 2', () => {
  const dir = mkdtempSync(join(tmpdir(), 'go-test-retry-'));
  writeFileSync(join(dir, 'unit.json'), flakyReport);
  writeFileSync(join(dir, 'bad-quarantine'), 'one-field\n');
  for (const args of [[], [join(dir, 'missing.json')],
    [join(dir, 'unit.json'), '--quarantine', join(dir, 'missing')],
    [join(dir, 'unit.json'), '--quarantine', join(dir, 'bad-quarantine')]]) {
    const res = runScript(dir, args);
    assert.equal(res.status, 2, `${args}: ${res.stdout}${res.stderr}`);
    assert.match(res.stderr, /usage: go-test-retry\.mjs/);
  }
});

test('command line: a missing go fails the step', () => {
  const dir = mkdtempSync(join(tmpdir(), 'go-test-retry-'));
  writeFileSync(join(dir, 'unit.json'), flakyReport);
  const res = runScript(dir, [join(dir, 'unit.json')], { PATH: dir });
  assert.equal(res.status, 1, res.stdout + res.stderr);
  assert.match(res.stderr, /cannot run go test/);
});

for (const action of ['skip', 'missing']) {
  test(`a passing parent cannot hide a ${action} result for a failed child`, () => {
    const first = text(failedPackage(pkgA, ev('run', pkgA, 'TestA'),
      oneTest(pkgA, 'TestA/b', 'fail'), ev('fail', pkgA, 'TestA')));
    const child = action === 'missing' ? [] : oneTest(pkgA, 'TestA/b', action);
    const again = text(passedPackage(pkgA, ev('run', pkgA, 'TestA'), child,
      ev('pass', pkgA, 'TestA')));
    const result = retryFailures(first, {}, () => again);
    assert.deepEqual(result.flaky, []);
    assert.match(result.failed[0].rerun, /TestA\/b/);
  });
}

test('a truncated rerun needs a package pass', () => {
  const result = retryFailures(flakyReport, {}, () => text(oneTest(pkgA, 'TestFlaky', 'pass')));
  assert.deepEqual(result.failed.map((t) => t.test), ['TestFlaky']);
});

for (const command of ['exit 2', 'kill -TERM $$']) {
  test(`a passing stream cannot hide process failure: ${command}`, () => {
    const dir = mkdtempSync(join(tmpdir(), 'go-test-retry-'));
    writeFileSync(join(dir, 'unit.json'), flakyReport);
    fakeGo(dir, text(passedPackage(pkgA, oneTest(pkgA, 'TestFlaky', 'pass'))), command);
    const res = runScript(dir, [join(dir, 'unit.json')]);
    assert.equal(res.status, 1);
    assert.match(res.stderr, /go test rerun/);
  });
}
