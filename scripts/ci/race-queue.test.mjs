import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';

const cli = 'github.com/pg-sage/sidecar/cmd/pg_sage_sidecar';
const a = cli + '/sub';
const b = cli + '_other';
const rows = [a + ' 0 0', cli + ' 1 2', b + ' 4 0'];
const flags = '-race -cover -tags=integration -count=1 -timeout 2400s -p 3 -parallel 6 -json';

// Fake Go records each process and its result. Hosted CI exercises real package and DB lifetimes.
function schedule(input, first = 0, rest = 0) {
  const script = [
    'go() {',
    '  echo "$*"',
    '  if [[ $2 == "' + cli + '" ]]; then return ' + first + '; fi',
    '  return ' + rest,
    '}',
    'source scripts/ci/race-queue.sh',
  ].join('\n');
  const result = spawnSync('bash', ['-c', script], {
    input: input.join('\n') + '\n', encoding: 'utf8', timeout: 10000,
  });
  assert.ifError(result.error);
  return result;
}

test('PG19 runs the command alone, then every remaining package with the same flags', () => {
  for (const [first, rest] of [[0, 0], [1, 0], [0, 1], [1, 1], [2, 1], [1, 2]]) {
    const result = schedule(rows, first, rest);
    assert.equal(result.status, Math.max(first, rest), result.stderr);
    assert.deepEqual(result.stdout.trim().split(/\r?\n/), [
      'test ' + cli + ' ' + flags,
      'test ' + a + ' ' + b + ' ' + flags,
    ]);
  }
});

test('never start a partial or ambiguous run', () => {
  for (const input of [
    [], [rows[1]], [rows[0], rows[2]], [...rows, rows[1]], [...rows, rows[0]],
    [...rows, 'bad 1'], [...rows, '-skip 1 0'], [...rows, 'bad 0 x'],
  ]) {
    const result = schedule(input);
    assert.equal(result.status, 2);
    assert.equal(result.stdout, '');
    assert.match(result.stderr, /inventory/);
  }
});

test('only PG19 queues packages, retaining a single full stream for the existing gates', () => {
  const ci = readFileSync('.github/workflows/ci.yml', 'utf8').replaceAll('\r\n', '\n');
  const job = ci.split('\n  integration-matrix:\n')[1].split(/\n  [\w-]+:\n/)[0];
  const run = job.split('name: Integration tests (race detector)')[1].split('\n      - name:')[0];
  const text = run.replace(/\\\n/g, '').replace(/\s+/g, ' ');
  const branch = "if [[ '$" + "{{ matrix.pg }}' == 19 ]]; then ";
  const queue = 'bash ../scripts/ci/race-queue.sh < ../integration.packages';
  const output = ' > ../integration.json || status=$?';
  assert.ok(text.includes(branch + queue + output + ' else go test ./... ' + flags + output));
  assert.equal(text.match(/go-test-retry\.mjs/g)?.length, 1);
  assert.ok(text.includes('first-attempt.mjs < ../integration.json ../integration.packages'));
  assert.ok(text.includes('go-test-stream.mjs ../integration.json ../integration.packages'));
  assert.ok(text.includes('--packages ../integration.packages'));
  assert.ok(text.includes('exit $status'));
});
