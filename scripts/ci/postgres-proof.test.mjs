// Each call inspects immutable job records. No database or shared state.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { requireJobs } from './ci-gate.mjs';
import { provesJob } from './promote-check.mjs';

const major17 = 'Unit and integration tests (race detector)';
const others = 'Integration tests (race detector)';
const server = 'Check the PostgreSQL server (CI image)';
const budget = 'Skip budget';
const extra = ['Sidecar end-to-end tests', 'Coverage floors'];
const only19 = ['Start and verify PostgreSQL 19', 'Remove PostgreSQL 19'];
const workflow = readFileSync(new URL('../../.github/workflows/ci.yml', import.meta.url), 'utf8');

function job(name, steps) {
  return { name, conclusion: 'success',
    steps: steps.map(step => ({ name: step, conclusion: 'success' })) };
}

for (const major of [14, 15, 16, 17, 18, 19]) {
  const is17 = major === 17;
  const name = is17 ? 'test' : 'integration-matrix (' + major + ')';
  const race = is17 ? major17 : others;
  const labels = [...(major === 19 ? only19 : [server]), race, budget];
  if (is17 || major === 19) labels.push(...extra);
  test('PG' + major + ' promotion requires the complete scheduled server checks', () => {
    const prove = value => provesJob(value, name, race);
    const block = workflow.split('\n  ' + (is17 ? name : 'integration-matrix') + ':')[1]
      .split(/\n  [\w-]+:/)[0];
    assert.equal(prove(job(name, labels)), true);
    assert.equal(prove(job(name, [])), false);
    assert.equal(prove(null), false);
    for (const label of labels) {
      assert.ok(block.includes('- name: ' + label), label);
      const rest = labels.filter(s => s !== label);
      assert.equal(prove(job(name, rest)), false, 'missing ' + label);
      assert.equal(prove(job(name, [...labels, label])), false, 'duplicate ' + label);
      for (const conclusion of ['skipped', 'failure', 'cancelled', undefined]) {
        const changed = job(name, labels);
        changed.steps.find(s => s.name === label).conclusion = conclusion;
        assert.equal(prove(changed), false, label + ' ' + conclusion);
      }
    }
  });
}

test('PG17 historical evidence must reject partial green jobs at their own step', () => {
  const labels = [server, major17, ...extra, budget];
  for (const label of labels) {
    const partial = job('test', labels.filter(s => s !== label));
    assert.throws(() => requireJobs([partial]), e => e.message.includes('test ' + label), label);
  }
  const complete = job('test', labels);
  assert.throws(() => requireJobs([complete, complete]), /unique .*test/);
});

test('local incident example enables the benchmark on a disposable target', () => {
  const doc = readFileSync(new URL('../../sidecar/sre-bench/README.md', import.meta.url), 'utf8');
  const block = doc.split('```sh').map(part => part.split('```')[0])
    .find(part => part.includes('TestPGIncidentBench') && part.includes('go test'));
  assert.ok(block);
  assert.ok(block.includes('SAGE_BENCH_RUN=1'));
  assert.ok(block.includes('SAGE_TEST_DATABASE_URL:?'));
  assert.doesNotMatch(block, /postgres(ql)?:\/\//);
});
