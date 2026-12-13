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
// tag. It cannot fail a job: on any error it reports skip=false and the
// job runs its tests as before.
//
// Usage: node scripts/ci/promote-check.mjs --job <job name> --step <step name>
// Reads GITHUB_TOKEN, GITHUB_REPOSITORY, GITHUB_SHA, GITHUB_RUN_ID,
// GITHUB_REF, GITHUB_API_URL; writes skip and proof to GITHUB_OUTPUT.
// Exit status: 0 always, except 2 for bad usage.
import { appendFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const workflowFile = 'ci.yml';
const maxRuns = 20;
const maxJobPages = 5;

export function parseArgs(argv) {
  const opts = { job: '', step: '' };
  for (let i = 0; i < argv.length; i += 2) {
    const value = argv[i + 1];
    if ((argv[i] !== '--job' && argv[i] !== '--step') || !value) {
      throw new Error(`unexpected argument ${argv[i]}`);
    }
    opts[argv[i].slice(2)] = value;
  }
  if (!opts.job || !opts.step) throw new Error('--job and --step are both required');
  return opts;
}

export const isReleaseTag = (ref) => (ref ?? '').startsWith('refs/tags/v');

// isCandidate: another run of this commit that tested the commit itself.
export function isCandidate(run, sha, runId) {
  return run?.head_sha === sha && String(run.id) !== String(runId) &&
    run.event !== 'pull_request' && run.event !== 'pull_request_target';
}

// provesJob: the job succeeded and so did its test step.
export function provesJob(job, name, step) {
  return job?.name === name && job.conclusion === 'success' &&
    (job.steps ?? []).some((s) => s.name === step && s.conclusion === 'success');
}

async function getJSON(fetchImpl, url, token) {
  const res = await fetchImpl(url, { headers: {
    Accept: 'application/vnd.github+json', 'X-GitHub-Api-Version': '2022-11-28',
    ...(token ? { Authorization: `Bearer ${token}` } : {}) } });
  if (!res.ok) throw new Error(`GET ${url}: HTTP ${res.status}`);
  return res.json();
}

// findProof returns the URL of a job that proves this one, or ''.
export async function findProof({ api, repo, sha, runId, job, step, token, fetchImpl }) {
  const base = `${api}/repos/${repo}/actions`;
  const listed = await getJSON(fetchImpl,
    `${base}/workflows/${workflowFile}/runs?head_sha=${sha}&per_page=100`, token);
  const runs = (listed.workflow_runs ?? []).filter((r) => isCandidate(r, sha, runId));
  for (const run of runs.slice(0, maxRuns)) {
    for (let page = 1; page <= maxJobPages; page += 1) {
      const got = await getJSON(fetchImpl,
        `${base}/runs/${run.id}/jobs?filter=all&per_page=100&page=${page}`, token);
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
    if (!isReleaseTag(env.GITHUB_REF)) {
      return { skip: false, proof, note: 'already green on this commit; only a v* tag skips' };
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
