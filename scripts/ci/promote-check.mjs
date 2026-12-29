#!/usr/bin/env node
// Tells a tag's CI job whether its tests already passed on the tagged
// commit. A release tag points at a commit that master's run has tested;
// running the same suites again on the tag only adds a second chance for a
// flaky test to fail the release (and about 80 minutes per job). When this
// script finds proof, the job skips its test steps and succeeds.
//
// Proof is strict: another run of the same workflow, on the same commit
// SHA, in which a job of the same name succeeded AND its test step
// (--step) itself succeeded, so a job that was promoted, and ran nothing,
// is never proof for the next one. Pull request runs do not count: they
// test a merge commit, not the tagged one.
//
// The check runs on every event, so a mistake in it shows on a pull
// request and not on release day, but it promotes (skip=true) only on a v*
// tag push. On lookup errors it reports skip=false and the
// job runs its tests as before.
//
// Usage: node scripts/ci/promote-check.mjs --job <job name> --step <step name>
// Reads GITHUB_TOKEN, GITHUB_REPOSITORY, GITHUB_SHA, GITHUB_RUN_ID,
// GITHUB_REF, GITHUB_EVENT_NAME, GITHUB_API_URL; writes skip and proof to GITHUB_OUTPUT.
// A matching tag missing --require-file returns 1. Bad usage returns 2.
import { appendFileSync, statSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { integrationSteps } from './ci-gate.mjs';

export const workflowFile = 'ci.yml';
const maxRuns = 20;
const maxJobPages = 5;

export function parseArgs(argv) {
  const opts = {};
  for (let i = 0; i < argv.length; i += 2) {
    const key = argv[i];
    const value = argv[i + 1];
    if (!['--job', '--step', '--require-file', '--for-tag'].includes(key) ||
        !value?.trim() || value.startsWith('--') || key.slice(2) in opts) {
      throw new Error('unexpected argument ' + key);
    }
    opts[key.slice(2)] = value;
  }
  if (Boolean(opts.job) !== Boolean(opts.step) ||
      Boolean(opts['require-file']) !== Boolean(opts['for-tag']) ||
      !(opts.job || opts['require-file'])) {
    throw new Error('pair --job with --step and --require-file with --for-tag');
  }
  return opts;
}

export const isReleaseTag = (ref) => (ref ?? '').startsWith('refs/tags/v');

// isCandidate: another run of this commit that tested the commit itself.
export function isCandidate(run, sha, runId) {
  return run?.head_sha === sha && String(run.id) !== String(runId) &&
    run.event !== 'pull_request' && run.event !== 'pull_request_target';
}

// A successful job must include each of the PostgreSQL checks its leg runs.
export function provesJob(job, name, step) {
  if (job?.name !== name || job.conclusion !== 'success' || !Array.isArray(job.steps)) {
    return false;
  }
  const required = integrationSteps(name) ?? [step];
  return required.includes(step) && required.every(label => {
    const matches = job.steps?.filter(s => s.name === label);
    return matches?.length === 1 && matches[0].conclusion === 'success';
  });
}

async function getJSON(fetchImpl, url, token) {
  const res = await fetchImpl(url, { headers: {
    Accept: 'application/vnd.github+json', 'X-GitHub-Api-Version': '2022-11-28',
    ...(token ? { Authorization: `Bearer ${token}` } : {}) } });
  if (!res.ok) throw new Error(`GET ${url}: HTTP ${res.status}`);
  return res.json();
}

// findProof returns the URL of a job that proves this one, or ''.
export async function findProof({ workflows = [workflowFile], ...opts }) {
  for (const file of workflows) {
    if (!/^[A-Za-z0-9_-]+\.ya?ml$/.test(file)) throw new Error('invalid workflow name');
    const proof = await workflowProof(file, opts);
    if (proof) return proof;
  }
  return '';
}

async function workflowProof(file, { api, repo, sha, runId, job, step, token, fetchImpl }) {
  const base = `${api}/repos/${repo}/actions`;
  const listed = await getJSON(fetchImpl,
    `${base}/workflows/${file}/runs?head_sha=${sha}&per_page=100`, token);
  const runs = (listed.workflow_runs ?? []).filter((r) => isCandidate(r, sha, runId));
  for (const run of runs.slice(0, maxRuns)) {
    for (let page = 1; page <= maxJobPages; page += 1) {
      const got = await getJSON(fetchImpl,
        `${base}/runs/${run.id}/jobs?filter=latest&per_page=100&page=${page}`, token);
      const jobs = got.jobs ?? [];
      const proof = jobs.find((j) => provesJob(j, job, step));
      if (proof) return proof.html_url || `${run.html_url}`;
      if (jobs.length < 100) break;
    }
  }
  return '';
}

// decide never throws: an error is a reason to run the tests.
export async function decide(env, opts, fetchImpl) {
  const missing = ['GITHUB_REPOSITORY', 'GITHUB_SHA', 'GITHUB_RUN_ID'].filter((k) => !env[k]);
  if (missing.length > 0) return { skip: false, proof: '', note: `${missing.join(', ')} unset` };
  try {
    const proof = await findProof({ api: env.GITHUB_API_URL || 'https://api.github.com',
      repo: env.GITHUB_REPOSITORY, sha: env.GITHUB_SHA, runId: env.GITHUB_RUN_ID,
      job: opts.job, step: opts.step, token: env.GITHUB_TOKEN, fetchImpl });
    if (!proof) return { skip: false, proof: '', note: 'no earlier green run of this commit' };
    if (env.GITHUB_EVENT_NAME !== 'push' || !isReleaseTag(env.GITHUB_REF)) {
      return { skip: false, proof, note: 'already green on this commit; only a v* tag skips on push' };
    }
    return { skip: true, proof, note: 'already green on this commit' };
  } catch (error) {
    return { skip: false, proof: '', note: `check failed (${error.message})` };
  }
}

async function main(argv, env) {
  let opts;
  try {
    opts = parseArgs(argv);
  } catch (error) {
    console.error(`promote-check: ${error.message}`);
    console.error('usage: promote-check.mjs --job <job name> --step <step name>');
    return 2;
  }
  const path = opts['require-file'];
  if (path && env.GITHUB_REF?.startsWith('refs/tags/' + opts['for-tag'])) {
    try {
      if (!statSync(path).isFile()) throw Error('expected a file');
    } catch (error) {
      console.error('Missing required release evidence ' + path + ': ' + error.message);
      return 1;
    }
  }
  if (!opts.job) return 0;
  const verdict = await decide(env, opts, globalThis.fetch);
  const where = verdict.proof ? `: ${verdict.proof}` : '';
  if (verdict.skip) {
    console.log(`::notice title=${opts.job}: tests skipped::${verdict.note}${where}`);
  } else if (verdict.note.startsWith('check failed')) {
    console.log(`::warning title=${opts.job}: promote check::${verdict.note}; running the tests`);
  } else {
    console.log(`promote-check: ${opts.job} runs its tests: ${verdict.note}${where}`);
  }
  if (env.GITHUB_OUTPUT) {
    appendFileSync(env.GITHUB_OUTPUT, `skip=${verdict.skip}\nproof=${verdict.proof}\n`);
  }
  return 0;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  process.exitCode = await main(process.argv.slice(2), process.env);
}
