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

const majors = [14, 15, 16, 17, 18, 19];
const shards = ['core-a', 'core-b', 'reactive-a', 'reactive-b', 'runway-a', 'runway-b'];
const race = 'Integration tests (race detector)';
const setup = 'Start and verify PostgreSQL 19';
const cleanup = 'Remove PostgreSQL 19';
function passed(name, ...steps) {
  return { name, conclusion: 'success',
    steps: steps.map(step => ({ name: step, conclusion: 'success' })) };
}

function evidence() {
  const jobs = ['lint', 'security', 'container-health', 'helm-chart', 'alert-rules',
    'test-arm64', 'web-e2e-full', 'agent-servers', 'perfgate', 'windows-key-files']
    .map(name => passed(name));
  jobs.push(passed('test', 'Unit and integration tests (race detector)'));
  jobs.push(passed('app', 'Run wired checks and both first-hour journeys'));
  for (const pg of majors) {
    const before = pg === 19 ? [setup] : ['Check the PostgreSQL server (CI image)'];
    const after = pg === 19 ? [cleanup] : [];
    if (pg !== 17) jobs.push(passed('integration-matrix (' + pg + ')',
      ...before, race, 'Skip budget', ...after));
    jobs.push(passed('safety-bench (' + pg + ')', ...before, 'AgentSafetyBench', ...after));
    for (const shard of shards) {
      jobs.push(passed('bench (' + pg + ', ' + shard + ')', ...before,
        'PGIncidentBench (' + shard + ')', ...after));
    }
  }
  return jobs;
}

test('every backend or unknown change requires a distinct PG19 PR result', () => {
  const master = { id: 45, conclusion: 'success' };
  for (const [paths, required] of [
    [[], true], [['.github/workflows/ci.yml'], true], [['unknown'], true],
    [['sidecar/internal/schema/db.go'], true], [['sidecar/cmd/app/main.go'], true],
    [['sidecar/web/src/App.jsx'], false], [['docs/installation.md'], false],
  ]) {
    const plan = select(paths);
    assert.equal(plan.go, required);
    assert.equal(plan.pg19, required, paths.join(','));
    const jobs = Object.fromEntries(Object.entries({ ...plan, changes: true })
      .map(([key, run]) => [key, { result: run ? 'success' : 'skipped' }]));
    assert.equal(requireGreen(plan, jobs, master, []), true);
    for (const result of ['failure', 'cancelled', undefined, ...(required ? ['skipped'] : [])]) {
      assert.throws(() => requireGreen(plan, { ...jobs, pg19: { result } }, master, []), /pg19/);
    }
  }
});

test('green workflow with skipped proof steps cannot certify a release', () => {
  const jobs = evidence();
  assert.equal(requireJobs(jobs), true);
  assert.throws(() => requireJobs([]), /Missing .* proof/);
  for (const job of jobs) {
    assert.throws(() => requireJobs(jobs.filter(j => j !== job)), /Missing .* proof/, job.name);
    for (const step of job.steps) {
      for (const result of ['skipped', 'failure', 'cancelled', undefined]) {
        const bad = structuredClone(jobs);
        const changed = bad.find(j => j.name === job.name);
        changed.steps.find(s => s.name === step.name).conclusion = result;
        assert.throws(() => requireJobs(bad), /Missing .* proof/, job.name + ': ' + step.name);
      }
    }
  }
});

test('require exact major and shard identities even with enough green jobs', () => {
  for (const [victim, replacement] of [
    ['bench (19, core-a)', 'bench (19, core-b)'],
    ['bench (14, runway-a)', 'bench (19, extra)'],
    ['bench (19, reactive-b)', 'bench (20, reactive-b)'],
    ['safety-bench (19)', 'safety-bench (18)'],
    ['integration-matrix (19)', 'integration-matrix (17)'],
  ]) {
    const jobs = evidence();
    const original = jobs.find(j => j.name === victim);
    for (const extra of [original, passed(replacement), { ...original, conclusion: 'skipped' }]) {
      assert.throws(() => requireJobs([...jobs, extra]), /Missing .* proof/);
    }
    original.name = replacement;
    assert.throws(() => requireJobs(jobs), /Missing .* proof/);
  }
});

test('a tag may reuse only complete same-major PG19 integration evidence', async () => {
  const name = 'integration-matrix (19)';
  const good = evidence().find(j => j.name === name);
  const prove = jobs => findProof({ api: 'api', repo: 'owner/repo', sha: 'sha', runId: 3,
    job: name, step: race, fetchImpl: async url => ({
      ok: true, json: async () => url.includes('/jobs?') ? { jobs } : {
        workflow_runs: [{ id: 2, event: 'push', head_sha: 'sha', html_url: 'proof' }],
      },
    }) });
  assert.equal(await prove([good]), 'proof');
  assert.equal(await prove([{ ...good, name: 'integration-matrix (18)' }]), '');
  for (const step of good.steps) {
    assert.equal(await prove([{ ...good, steps: good.steps.filter(s => s !== step) }]), '');
  }
});
