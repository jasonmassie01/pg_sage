import { appendFileSync, existsSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export function select(paths) {
  const docs = p => p.startsWith('docs/') || p.endsWith('.md') || p === 'mkdocs.yml';
  const web = p => p.startsWith('sidecar/web/');
  const code = p => /^sidecar\/(cmd|internal)\//.test(p);
  const unknown = paths.length === 0 || paths.some(p => !docs(p) && !web(p) && !code(p));
  const docsOnly = !unknown && paths.every(docs);
  const go = unknown || paths.some(p => code(p) && !docs(p));
  const startup = unknown || paths.some(p => !docs(p) &&
    /^sidecar\/(cmd\/pg_sage_sidecar|internal\/(startup|config|ownerfile))\//.test(p));
  return {
    static: true,
    web: !docsOnly,
    browser: !docsOnly,
    go,
    pg19: go,
    app: !docsOnly,
    security: unknown || paths.some(p => p.endsWith('package-lock.json')),
    quickstart: startup || paths.some(docs),
    windows: startup,
    previous: unknown || paths.some(p => !docs(p) && p.startsWith('sidecar/internal/schema/')),
  };
}

export function requireGreen(plan, jobs, master, labels) {
  for (const [job, required] of Object.entries({ ...plan, changes: true })) {
    const result = jobs[job]?.result;
    if (result !== 'success' && (required || result !== 'skipped')) {
      throw Error(job + ' did not pass (' + (result || 'absent') + ')');
    }
  }
  if (!master?.id || !master.conclusion) throw Error('No completed master run found');
  if (master.conclusion !== 'success' && !labels.includes('fixes-master')) {
    throw Error('master is red since ' + master.id + '. Fix it first or add the label fixes-master.');
  }
  return true;
}

export function p90(seconds) {
  return seconds.length < 10 ? null : seconds.slice(0, 10).sort((a, b) => a - b)[8];
}

export function requireRelease(tag, comprehension, runs, sha) {
  if (/^v2\.8\./.test(tag) && !comprehension) {
    throw Error('Missing owner review in docs/research/comprehension-2.md');
  }
  if (!(Number(tag.slice(1).split('.')[0]) >= 3)) return true;
  const green = runs.filter(r => r.head_sha === sha && r.conclusion === 'success' &&
    r.status === 'completed');
  if (!green.some(r => r.event === 'push' && r.head_branch === 'master')) {
    throw Error('Missing green master push for ' + sha);
  }
  if (!green.some(r => ['schedule', 'workflow_dispatch'].includes(r.event))) {
    throw Error('Missing nightly proof. Run gh workflow run ci.yml --ref <tag or branch>');
  }
  return true;
}

const ciServer = 'Check the PostgreSQL server (CI image)';
const pg19Server = ['Start and verify PostgreSQL 19', 'Remove PostgreSQL 19'];

// Historical proof and promotion must require the same checks on each major.
export function integrationSteps(name) {
  const full = name === 'test';
  const major = /^integration-matrix \((14|15|16|18|19)\)$/.exec(name)?.[1];
  if (!full && !major) return name.startsWith('integration-matrix') ? [] : undefined;
  const race = full ? 'Unit and integration tests (race detector)' :
    'Integration tests (race detector)';
  const journeys = full || major === '19' ? ['Sidecar end-to-end tests', 'Coverage floors'] : [];
  return [...(major === '19' ? pg19Server : [ciServer]), race, 'Skip budget', ...journeys];
}

// Count identities and their actual steps. A green wrapper can have skipped its work.
function expectedLegs() {
  const legs = new Map();
  const shards = ['core-a', 'core-b', 'reactive-a', 'reactive-b', 'runway-a', 'runway-b'];
  for (const pg of [14, 15, 16, 17, 18, 19]) {
    const server = pg === 19 ? pg19Server : [ciServer];
    const name = pg === 17 ? 'test' : 'integration-matrix (' + pg + ')';
    legs.set(name, integrationSteps(name));
    legs.set('safety-bench (' + pg + ')', [...server, 'AgentSafetyBench']);
    for (const shard of shards) {
      legs.set('bench (' + pg + ', ' + shard + ')', [...server, 'PGIncidentBench (' + shard + ')']);
    }
  }
  return legs;
}

export function requireJobs(jobs) {
  const missing = name => {
    throw Error('Missing ' + name +
      ' proof. Run gh workflow run ci.yml --ref <tag or branch>');
  };
  const required = expectedLegs();
  required.set('app', ['Run wired checks and both first-hour journeys']);
  for (const name of ['lint', 'security', 'container-health', 'helm-chart', 'alert-rules',
    'test-arm64', 'web-e2e-full', 'perfgate', 'windows-key-files']) {
    required.set(name, []);
  }
  const auditCheck = 'pgaudit correlation and attribution dealloc tests (race detector)';
  const skipCheck = 'Skip budget (no test may skip on its own servers)';
  required.set('agent-servers (broker)', [auditCheck, skipCheck]);
  required.set('agent-servers (pgaudit)', [auditCheck, skipCheck,
    'Kill switch tests (race detector)', 'Audit chain memory bound (no race detector)']);
  for (const job of jobs) {
    const steps = required.get(job.name);
    if (!steps) {
      if (/^(?:test|bench|safety-bench|integration-matrix|agent-servers)(?: |$)/.test(job.name)) {
        missing('unique matrix job ' + job.name);
      }
      continue;
    }
    if (job.conclusion !== 'success') missing(job.name);
    for (const step of steps) {
      const found = job.steps?.filter(s => s.name === step);
      if (found?.length !== 1 || found[0].conclusion !== 'success') missing(job.name + ' ' + step);
    }
    required.delete(job.name);
  }
  if (required.size) missing(required.keys().next().value);
  return true;
}

async function checkRun(run) {
  const jobs = [];
  for (let page = 1; page <= 5; page++) {
    const result = await api('/actions/runs/' + run.id +
      '/jobs?filter=latest&per_page=100&page=' + page);
    jobs.push(...result.jobs);
    if (jobs.length >= result.total_count) return requireJobs(jobs);
  }
  throw Error('Incomplete job list for run ' + run.id);
}

const env = process.env;
async function api(path) {
  const url = env.GITHUB_API_URL + '/repos/' + env.GITHUB_REPOSITORY + path;
  const res = await fetch(url, { headers: { Authorization: 'Bearer ' + env.GITHUB_TOKEN } });
  if (!res.ok) throw Error('Evidence unavailable, HTTP ' + res.status + ' on ' + path);
  return res.json();
}

async function release() {
  const tag = env.GITHUB_REF_NAME;
  const later = Number(tag.slice(1).split('.')[0]) >= 3;
  const runs = later ? await api('/actions/workflows/ci.yml/runs?head_sha=' +
    env.GITHUB_SHA + '&per_page=100') : {};
  requireRelease(tag, existsSync('docs/research/comprehension-2.md'),
    runs.workflow_runs ?? [], env.GITHUB_SHA);
  if (!later) return;
  const verified = runs.workflow_runs.filter(r => r.head_sha === env.GITHUB_SHA &&
    r.status === 'completed' && r.conclusion === 'success');
  await checkRun(verified.find(r => r.event === 'push' && r.head_branch === 'master'));
  await checkRun(verified.find(r => ['schedule', 'workflow_dispatch'].includes(r.event)));
  const blocked = await api('/issues?state=open&labels=blocks-release&per_page=1');
  if (blocked.length) throw Error('Open blocks-release issue ' + blocked[0].html_url);
  const quarantine = readFileSync('sidecar/.flaky-quarantine', 'utf8');
  if (quarantine.split('\n').some(l => l.trim() && !l.trim().startsWith('#'))) {
    throw Error('Resolve quarantined failures before release');
  }
}

async function timings() {
  const runs = await api('/actions/workflows/pr.yml/runs?event=pull_request&status=completed&per_page=30');
  const samples = [];
  for (const run of runs.workflow_runs) {
    if (samples.length >= 10) break;
    const { jobs } = await api('/actions/runs/' + run.id + '/jobs?per_page=100');
    const shards = jobs.filter(j => /^go \(/.test(j.name) && j.conclusion === 'success');
    const gate = jobs.find(j => j.name === 'gate' && j.completed_at);
    const starts = jobs.filter(j => j.started_at).map(j => Date.parse(j.started_at));
    if (shards.length !== 6 || !gate || !starts.length) continue;
    samples.push(Math.ceil((Date.parse(gate.completed_at) - Math.min(...starts)) / 1000));
  }
  const measured = p90(samples);
  const summary = measured ? 'Go PRs, last ten, p90 ' + measured + 's (target 900s)' :
    'Go PRs, ' + samples.length + ' of ten samples available for p90';
  appendFileSync(env.GITHUB_STEP_SUMMARY, summary + '\n');
}

async function main(cmd) {
  if (cmd === 'select') {
    const plan = select(readFileSync(0, 'utf8').split('\0').filter(Boolean));
    const output = { ...plan, plan: JSON.stringify(plan) };
    for (const [k, v] of Object.entries(output)) appendFileSync(env.GITHUB_OUTPUT, k + '=' + v + '\n');
  } else if (cmd === 'gate') {
    const { workflow_runs: runs } = await api('/actions/workflows/ci.yml/runs?' +
      'branch=master&event=push&status=completed&per_page=1');
    requireGreen(JSON.parse(env.PLAN), JSON.parse(env.RESULTS), runs[0], JSON.parse(env.LABELS || '[]') ?? []);
    try { await timings(); }
    catch (err) { console.warn('Timing summary unavailable', err.message); }
  } else if (cmd === 'proof') await release();
  else throw Error('expected select, gate or proof');
}

if (process.argv[1] === fileURLToPath(import.meta.url)) await main(process.argv[2]);
