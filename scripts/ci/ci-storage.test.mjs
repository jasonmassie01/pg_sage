import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const workflow = readFileSync(new URL('../../.github/workflows/ci.yml', import.meta.url), 'utf8')
  .replaceAll('\r\n', '\n');

// Static workflow contract. Real concurrent package and database lifetimes run in hosted CI.
for (const name of ['test', 'integration-matrix']) {
  test(name + ' bounds scratch storage only on the shared race server', () => {
    const job = workflow.split('\n  ' + name + ':\n')[1]?.split(/\n  [\w-]+:\n/)[0];
    assert.ok(job, 'missing race job');
    const [shared, exclusive] = job.split('\n      postgres-exclusive:\n');
    assert.ok(exclusive, 'missing separate server for cluster-wide measurements');
    assert.match(shared, /^          PGDATA: \/pg-sage-ci\/data$/m);
    assert.match(shared, /^          --tmpfs \/pg-sage-ci:rw,size=3g$/m);
    assert.doesNotMatch(exclusive, /--tmpfs|PGDATA:/);
  });
}

// Statement eviction is server-wide. The small-server measurement needs the
// fresh instance before the other package can add unrelated statements.
test('run the eviction measurement first, one package at a time', () => {
  const job = workflow.split('\n  agent-servers:\n')[1]?.split(/\n  [\w-]+:\n/)[0];
  assert.ok(job, 'missing small statement server job');
  const commands = (job.replace(/\\\n\s*/g, ' ').match(/go test [^\n]+/g) || [])
    .filter(line => line.includes('./internal/pgaudit'));
  assert.equal(commands.length, 1);
  const args = commands[0].split(/\s+/);
  assert.deepEqual(args.slice(2, 6), ['-p', '1', './internal/agentguard/broker',
    './internal/pgaudit']);
  for (const flag of ['-race', '-count=1', '-json', '-run']) {
    assert.ok(args.includes(flag), 'missing ' + flag);
  }
  assert.equal(args[args.indexOf('-timeout') + 1], '600s');
});
