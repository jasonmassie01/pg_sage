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
