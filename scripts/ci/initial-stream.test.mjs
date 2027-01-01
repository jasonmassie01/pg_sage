// A retry of one test must not hide missing evidence elsewhere in the suite.
// Deterministic interleaving models separate go test package workers.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { retryFailures } from './go-test-retry.mjs';

const row = (Action, Package, Test, Output) => JSON.stringify({ Action, Package, Test, Output });
const failure = [row('start', 'a'), row('run', 'a', 'TestA'), row('fail', 'a', 'TestA'),
  row('output', 'a', null, 'FAIL\n'), row('fail', 'a')];
const pass = [row('run', 'a', 'TestA'), row('pass', 'a', 'TestA'), row('pass', 'a')];
const b = row('start', 'b');
const running = row('run', 'b', 'TestB');
const done = row('pass', 'b', 'TestB');
const end = row('pass', 'b');

for (const [reason, events] of [
  ['only a start', [b]],
  ['unfinished test', [b, running]],
  ['child still running', [b, running, row('run', 'b', 'TestB/sub'), done, end]],
  ['missing package result', [b, running, done]],
  ['a package pass with an unfinished test', [b, running, end]],
  ['a failed test in a passing package', [b, running, row('fail', 'b', 'TestB'), end]],
  ['conflicting terminal package events', [b, end, row('skip', 'b')]],
  ['a package restarted after success', [b, end, b]],
  ['a skipped package with work in flight', [b, running, row('skip', 'b')]],
  ['unreported build failure', [JSON.stringify({Action: 'build-fail', ImportPath: 'b'})]],
]) {
  test('retry must reject ' + reason, () => {
    const input = [events[0], ...failure, ...events.slice(1)].join('\n');
    let calls = 0;
    const result = retryFailures(input, {}, () => {
      calls++;
      return pass.join('\n');
    });
    assert.ok(result.blocked.some(reason => reason.includes('b')), JSON.stringify(result));
    assert.equal(calls, 0);
    assert.deepEqual(result.flaky, []);
  });
}

test('a terminal skip for a package without tests is valid', () => {
  const input = [b, ...failure, row('skip', 'b')].join('\n');
  const result = retryFailures(input, {}, () => pass.join('\n'));
  assert.deepEqual(result.blocked, []);
  assert.deepEqual(result.flaky.map(x => x.test), ['TestA']);
});

for (const diagnostic of [
  'test fixture cleanup failed: connect for fixture cleanup',
  'signal: killed', 'signal: terminated', 'exit status 2',
]) {
  test('a completed failure cannot hide ' + diagnostic, () => {
    const input = [...failure.slice(0, -1), row('output', 'a', null, diagnostic + '\n'),
      row('fail', 'a')].join('\n');
    const result = retryFailures(input, {}, () => pass.join('\n'));
    assert.equal(result.blocked.length, 1, JSON.stringify(result));
    assert.deepEqual(result.flaky, []);
  });
}

test('an ordinary exit status one after FAIL still allows a verified retry', () => {
  const input = [...failure.slice(0, -1), row('output', 'a', null, 'exit status 1\n'),
    row('fail', 'a')].join('\n');
  const result = retryFailures(input, {}, () => pass.join('\n'));
  assert.deepEqual(result.flaky.map(x => x.test), ['TestA']);
  assert.deepEqual(result.blocked, []);
});

test('a retry cannot skip a new unfinished subtest', () => {
  const input = failure.join('\n');
  const result = retryFailures(input, {},
    () => [pass[0], row('run', 'a', 'TestA/later'), ...pass.slice(1)].join('\n'));
  assert.equal(result.failed[0]?.test, 'TestA');
  assert.deepEqual(result.flaky, []);
});

test('only an ordinary test failure can enter the retry helper in CI', () => {
  const path = new URL('../../.github/workflows/ci.yml', import.meta.url);
  const steps = readFileSync(path, 'utf8').split(/\r?\n      - name: /)
    .filter(step => step.includes('node ../scripts/ci/go-test-retry.mjs'));
  assert.ok(steps.length >= 3);
  for (const step of steps) {
    assert.match(step, /if \[ "\$status" -eq 1 \]; then\s+status=0\s+node .*go-test-retry/);
    assert.match(step, /exit "\$status"|exit \$status/);
  }
});
