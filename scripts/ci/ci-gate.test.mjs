import assert from 'node:assert/strict';
import { test } from 'node:test';
import { select, requireGreen, p90, requireRelease, requireJobs } from './ci-gate.mjs';
import { findProof } from './promote-check.mjs';

test('only a closed allowlist can avoid the full gate', () => {
  const docs = select(['README.md', 'docs/a/b.md', 'mkdocs.yml']);
  assert.deepEqual(Object.keys(docs).filter(k => docs[k]), ['static', 'quickstart']);
  const web = select(['sidecar/web/src/App.jsx']);
  assert.equal(web.go, false);
  assert.equal(web.browser && web.app && web.web, true);
  const db = select(['sidecar/internal/schema/migrations.go']);
  assert.equal(db.previous && db.go && db.app, true);
  assert.equal(select(['sidecar/web/package-lock.json']).security, true);
  for (const paths of [[], ['unknown'], ['.github/workflows/pr.yml'], ['sidecar/go.mod']]) {
    assert.ok(Object.values(select(paths)).every(Boolean), JSON.stringify(paths));
  }
});

test('gate rejects accidental skips, missing evidence, failures and cancellations', () => {
  const plan = select(['README.md']);
  const jobs = { changes: { result: 'success' } };
  for (const [job, run] of Object.entries(plan)) {
    jobs[job] = { result: run ? 'success' : 'skipped' };
  }
  const failed = { id: 14, conclusion: 'failure' };
  const green = { id: 10, conclusion: 'success' };
  assert.throws(() => requireGreen(plan, jobs, failed, []), /master is red since 14/);
  assert.throws(() => requireGreen(plan, jobs, null, []), /master/);
  assert.equal(requireGreen(plan, jobs, failed, ['fixes-master']), true);
  assert.equal(requireGreen(plan, jobs, green, []), true);
  for (const result of ['cancelled', 'failure', 'skipped', null]) {
    const copy = { ...jobs, quickstart: { result } };
    assert.throws(() => requireGreen(plan, copy, failed, ['fixes-master']), /quickstart/);
  }
  assert.throws(() => requireGreen(plan, { ...jobs, static: undefined }, green, []), /static/);
  assert.throws(() => requireGreen(plan, { ...jobs, web: { result: 'failure' } }, green, []), /web/);
});

test('gate only reports a percentile once ten samples exist', () => {
  assert.equal(p90([1]), null);
  assert.equal(p90([9, 8, 7, 6, 5, 4, 3, 2, 1, 10]), 9);
});

test('release evidence is version-specific and requires the same revision', () => {
  assert.throws(() => requireRelease('v2.8.0', false, [], 'abc'), /comprehension-2/);
  assert.equal(requireRelease('v2.9.1', false, [], 'abc'), true);
  const run = { head_sha: 'abc', status: 'completed', conclusion: 'success' };
  const master = { ...run, event: 'push', head_branch: 'master' };
  const night = { ...run, event: 'schedule' };
  for (const other of [[], [{ ...night, head_sha: 'def' }], [{ ...night, event: 'pull_request' }]]) {
    assert.throws(() => requireRelease('v3.0.0', true, [master, ...other], 'abc'), /nightly/);
  }
  assert.equal(requireRelease('v3.0.0-rc.1', true, [master, night], 'abc'), true);
});

test('promote-check considers trusted workflows in order', async () => {
  const urls = [];
  const fetchImpl = async url => {
    urls.push(url);
    const run = { head_sha: 'sha', event: 'push', id: 40, html_url: 'proof' };
    return { ok: true, json: async () => ({
      workflow_runs: url.includes('master.yml') ? [run] : [],
      jobs: [{ name: 'job', conclusion: 'success',
        steps: [{ name: 'unit', conclusion: 'success' }] }],
    }) };
  };
  const proof = await findProof({ api: 'api', repo: 'owner/repo', sha: 'sha', runId: 42,
    job: 'job', step: 'unit', fetchImpl, workflows: ['ci.yml', 'master.yml'] });
  assert.equal(proof, 'proof');
  assert.equal(urls.length, 3);
});

test('green workflow with skipped proof steps cannot certify a release', () => {
  const app = { name: 'app', conclusion: 'success',
    steps: [{ name: 'Run wired checks and both first-hour journeys', conclusion: 'success' }] };
  const other = ['test', 'lint', 'security', 'container-health', 'helm-chart', 'alert-rules',
    'test-arm64', 'web-e2e-full', 'agent-servers', 'perfgate', 'windows-key-files',
    ...[14, 15, 16, 18].map(pg => 'integration-matrix (' + pg + ')'),
    ...Array.from({length: 30}, (_, i) => 'bench (' + i + ')'),
    ...Array.from({length: 5}, (_, i) => 'safety-bench (' + i + ')'),
  ].map(name => ({
    name, conclusion: 'success', steps: [{
      name: name === 'test' ? 'Unit and integration tests (race detector)' :
        'Integration tests (race detector)',
      conclusion: 'success',
    }],
  }));
  for (const victim of other.filter(j => j.name === 'test' || j.name.startsWith('integration-'))) {
    const jobs = other.map(j => j === victim ? { ...j, steps: [] } : j);
    assert.throws(() => requireJobs([...jobs, app]), /Missing .* proof/);
  }
  assert.equal(requireJobs([...other, app]), true);
  assert.throws(() => requireJobs(other), /app/);
  assert.throws(() => requireJobs([...other, { ...app, steps: [] }]), /journey/);
  assert.throws(() => requireJobs([...other.slice(1), app]), /test/);
  assert.throws(() => requireJobs([...other.slice(0, -1), app]), /safety-bench/);
  assert.throws(() => requireJobs([...other, app, { name: 'bench (late)',
    conclusion: 'skipped' }]), /bench/);
});
