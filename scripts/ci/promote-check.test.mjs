// Tests for promote-check.mjs. Run: node --test scripts/ci/
// No concurrent access tests: the check reads the Actions API and writes
// one output file; it changes nothing another run reads.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, readFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { decide, findProof, isCandidate, isReleaseTag, parseArgs, provesJob }
  from './promote-check.mjs';

const script = fileURLToPath(new URL('./promote-check.mjs', import.meta.url));
const sha = 'd6705957dd79b4935982b9fde9dc27366a637b95';
const stepName = 'Unit and integration tests (race detector)';
const opts = { job: 'test', step: stepName };
const env = { GITHUB_EVENT_NAME: 'push',
  GITHUB_REPOSITORY: 'o/r', GITHUB_SHA: sha, GITHUB_RUN_ID: '100',
  GITHUB_REF: 'refs/tags/v2.6.0', GITHUB_TOKEN: 't', GITHUB_API_URL: 'https://api.test' };

const run = (id, event, extra = {}) => ({ id, event, head_sha: sha,
  html_url: `https://gh.test/runs/${id}`, ...extra });
const job = (name, conclusion, stepConclusion, id = 1) => ({ name, conclusion,
  html_url: `https://gh.test/job/${id}`, steps: [{ name: 'Set up job', conclusion: 'success' },
    { name: stepName, conclusion: stepConclusion },
    ...['Check the PostgreSQL server (CI image)', 'Sidecar end-to-end tests',
      'Skip budget', 'Coverage floors'].map(label => ({ name: label, conclusion: 'success' }))] });

// fakeApi serves the runs list and each run's jobs, and records the URLs.
function fakeApi(runs, jobsByRun, seen = []) {
  return async (url, init) => {
    seen.push({ url, auth: init?.headers?.Authorization });
    const m = url.match(/\/runs\/(\d+)\/jobs\?.*page=(\d+)/);
    if (m) {
      const all = jobsByRun[m[1]] ?? [];
      const page = Number(m[2]);
      return { ok: true, json: async () => ({ jobs: all.slice((page - 1) * 100, page * 100) }) };
    }
    return { ok: true, json: async () => ({ workflow_runs: runs }) };
  };
}

test('happy path: a tag skips a job that passed on master for the same commit', async () => {
  const seen = [];
  const api = fakeApi([run(100, 'push'), run(90, 'push')],
    { 90: [job('lint', 'success', 'success'), job('test', 'success', 'success', 7)] }, seen);
  assert.deepEqual(await decide(env, opts, api),
    { skip: true, proof: 'https://gh.test/job/7', note: 'already green on this commit' });
  assert.match(seen[0].url, /api\.test\/repos\/o\/r\/actions\/workflows\/ci\.yml\/runs\?head_sha=d67/);
  assert.equal(seen[0].auth, 'Bearer t');
  assert.equal(seen.length, 2, 'the tag run itself (id 100) is never asked for its jobs');
});

test('manual and unclassified tag runs execute their own qualification', async () => {
  const api = fakeApi([run(90, 'push')], { 90: [job('test', 'success', 'success')] });
  for (const event of ['workflow_dispatch', 'schedule', undefined]) {
    const decision = await decide({ ...env, GITHUB_EVENT_NAME: event }, opts, api);
    assert.equal(decision.skip, false, 'event ' + event);
  }
});

test('the same proof on a branch, pull request or nightly run does not skip', async () => {
  const api = fakeApi([run(90, 'schedule')], { 90: [job('test', 'success', 'success')] });
  for (const ref of ['refs/heads/master', 'refs/pull/7/merge', '', undefined]) {
    const verdict = await decide({ ...env, GITHUB_REF: ref }, opts, api);
    assert.equal(verdict.skip, false, String(ref));
    assert.match(verdict.note, /only a v\* tag skips/);
  }
});

test('no proof: failed, promoted, cancelled or differently named jobs', async () => {
  const cases = {
    'the job failed': [job('test', 'failure', 'failure')],
    'the job was promoted itself (its test step was skipped)': [job('test', 'success', 'skipped')],
    'the job was cancelled': [job('test', 'cancelled', 'success')],
    'another job passed': [job('integration-matrix (14)', 'success', 'success')],
    'the step is missing': [{ name: 'test', conclusion: 'success', steps: [] }],
    'no jobs': [],
  };
  for (const [name, jobs] of Object.entries(cases)) {
    const verdict = await decide(env, opts, fakeApi([run(90, 'push')], { 90: jobs }));
    assert.deepEqual([verdict.skip, verdict.proof], [false, ''], name);
  }
});

test('pull request runs and runs of another commit are not candidates', async () => {
  const jobs = [job('test', 'success', 'success')];
  const runs = [run(80, 'pull_request'), run(81, 'pull_request_target'),
    run(82, 'push', { head_sha: 'other' })];
  const seen = [];
  const verdict = await decide(env, opts, fakeApi(runs, { 80: jobs, 81: jobs, 82: jobs }, seen));
  assert.equal(verdict.skip, false);
  assert.equal(seen.length, 1, 'no jobs request for a non-candidate run');
  assert.equal(isCandidate(run(100, 'push'), sha, '100'), false);
  assert.equal(isCandidate(run(90, 'workflow_dispatch'), sha, '100'), true);
});

test('proof on a later page of jobs, or in a later run, is found', async () => {
  const filler = Array.from({ length: 100 }, (_, i) => job(`bench (${i})`, 'success', 'success'));
  const api = fakeApi([run(90, 'push'), run(91, 'schedule')],
    { 90: [job('test', 'failure', 'failure')], 91: [...filler, job('test', 'success', 'success', 9)] });
  assert.equal(await findProof({ api: 'https://api.test', repo: 'o/r', sha, runId: '100',
    ...opts, fetchImpl: api }), 'https://gh.test/job/9');
});

test('any error runs the tests: HTTP failure, thrown fetch, missing variables', async () => {
  const http500 = async () => ({ ok: false, status: 500, json: async () => ({}) });
  const thrown = async () => { throw new Error('socket hang up'); };
  for (const api of [http500, thrown, undefined]) {
    const verdict = await decide(env, opts, api);
    assert.equal(verdict.skip, false);
    assert.match(verdict.note, /^check failed/);
  }
  const verdict = await decide({ ...env, GITHUB_SHA: '' }, opts, thrown);
  assert.deepEqual(verdict, { skip: false, proof: '', note: 'GITHUB_SHA unset' });
});

test('provesJob, isReleaseTag and parseArgs edges', () => {
  assert.equal(provesJob(undefined, 'test', stepName), false);
  assert.equal(provesJob({ name: 'test', conclusion: 'success' }, 'test', stepName), false);
  assert.deepEqual(['refs/tags/v1.0.0', 'refs/tags/x1', 'refs/heads/v1'].map(isReleaseTag),
    [true, false, false]);
  assert.deepEqual(parseArgs(['--step', 's', '--job', 'j']), { job: 'j', step: 's' });
  for (const bad of [[], ['--job', 'j'], ['--job'], ['--other', 'x'], ['j', 's']]) {
    assert.throws(() => parseArgs(bad));
  }
});

test('ci.yml names a real step of the same job as each proof step', () => {
  const ci = readFileSync(fileURLToPath(
    new URL('../../.github/workflows/ci.yml', import.meta.url)), 'utf8');
  const jobs = ci.split(/\n  (?=[a-z0-9-]+:\n)/);
  const calls = jobs.filter((j) => j.includes('promote-check.mjs'));
  assert.deepEqual(calls.map((j) => j.slice(0, j.indexOf(':'))), ['test', 'integration-matrix', 'app']);
  for (const body of calls) {
    const name = body.slice(0, body.indexOf(':'));
    const call = body.match(/promote-check\.mjs --job '([^']+)'\s+--step '([^']+)'/);
    assert.ok(call, `${name}: no --job and --step`);
    assert.ok(call[1] === name || call[1].startsWith(`${name} (`), `${name}: --job ${call[1]}`);
    assert.ok(body.includes(`- name: ${call[2]}\n`), `${name} has no step named ${call[2]}`);
    const ungated = body.split(/\n      - /).slice(1).filter((st) =>
      !st.startsWith('uses: actions/checkout@') && !st.includes('id: promote') &&
      !/\n        if: /.test(`\n        ${st}`));
    assert.deepEqual(ungated.map((st) => st.split('\n')[0]), [], `${name}: steps with no if`);
  }
});

test('command line: an unreachable API exits 0 with skip=false; bad usage exits 2', () => {
  const dir = mkdtempSync(join(tmpdir(), 'promote-check-'));
  const out = join(dir, 'output');
  const res = spawnSync(process.execPath, [script, '--job', 'test', '--step', stepName],
    { encoding: 'utf8', env: { ...env, PATH: process.env.PATH, GITHUB_OUTPUT: out,
      GITHUB_API_URL: 'http://127.0.0.1:9' } });
  assert.equal(res.status, 0, res.stdout + res.stderr);
  assert.match(res.stdout, /::warning title=test: promote check::check failed/);
  assert.equal(readFileSync(out, 'utf8'), 'skip=false\nproof=\n');
  const bad = spawnSync(process.execPath, [script, '--job', 'test'], { encoding: 'utf8' });
  assert.equal(bad.status, 2);
  assert.match(bad.stderr, /usage: promote-check\.mjs/);
});

test('require-file is fail-closed only for matching release tags', () => {
  const file = join(tmpdir(), 'absent-' + process.pid + '.md');
  for (const [ref, path, code] of [
    ['refs/tags/v2.8.0', file, 1],
    ['refs/tags/v2.8.0-rc.1', file, 1],
    ['refs/tags/v2.8.9', script, 0],
    ['refs/tags/v2.8.9', tmpdir(), 1],
    ['refs/tags/v2.9.0', file, 0],
    ['refs/heads/v2.8.0', file, 0],
  ]) {
    const args = [script, '--require-file', path, '--for-tag', 'v2.8.'];
    const result = spawnSync(process.execPath, args, {
      env: { ...process.env, GITHUB_REF: ref }, encoding: 'utf8',
    });
    assert.equal(result.status, code, result.stderr);
    if (code) assert.ok(result.stderr.includes(path));
  }
  const result = spawnSync(process.execPath, [script, '--job', 'app', '--step', 'journey',
    '--require-file', file, '--for-tag', 'v2.8.'], {
    env: { GITHUB_REF: 'refs/tags/v2.8.1' }, encoding: 'utf8',
  });
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes(file));
  for (const bad of [['--for-tag', 'v2.8.'], ['--require-file', 'file'],
    ['--for-tag', 'v2.8.', '--require-file', 'file', '--job', 'test']]) {
    assert.throws(() => parseArgs(bad));
  }
});
