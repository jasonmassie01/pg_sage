// Check the job, help text and report wiring. Synthetic stream tests exercise the Go reader.
// These immutable source checks have no shared state or external API calls.
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import assert from 'node:assert/strict';

const read = file => readFileSync(new URL('../../' + file, import.meta.url), 'utf8');

test('operators see when a retry cannot certify a PostgreSQL 19 first visit', () => {
  const doc = read('CONTRIBUTING.md').replace(/\s+/g, ' ');
  const job = read('.github/workflows/ci.yml').split('\n  integration-matrix:')[1]
    .split(/\n  [\w-]+:/)[0];
  for (const name of ['TestDocumentedQuickStart', 'TestFirstLookWithinAMinute']) {
    assert.ok(doc.includes(name), name + ' must be discoverable');
    assert.ok(job.includes(name), name + ' must be scheduled');
  }
  const gates = job.split('- name: Skip budget')[1].split('- name: Coverage floors')[0];
  assert.ok(gates.includes('reports+=(../e2e.json)'));
  assert.match(doc, /first attempt.*retry/i);
  assert.match(gates, /first attempt/i);
  assert.doesNotMatch(gates, /reports.*retry\.json/);
});

test('benchmark counts distinguish all observations from the promotion decision', () => {
  const doc = read('CONTRIBUTING.md').replace(/\s+/g, ' ');
  assert.match(doc, /all arms.*gated arms/i);
  assert.match(doc, /not_evaluated/);
  assert.match(doc, /PG17.*signing/i);
});
