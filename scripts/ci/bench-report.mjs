// Validate the files before leaving the runner, including jobs that never upload them.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

function incidentShard(report, env) {
  const expected = env.SAGE_BENCH_FAMILIES?.split(',').sort();
  const seen = new Set();
  if (!expected?.length || !Array.isArray(report.runs)) throw Error('Missing incident families');
  for (const run of report.runs) {
    if (!run?.family || !expected.includes(run.family)) throw Error('Unexpected incident family');
    seen.add(run.family);
  }
  if (!seen.size || seen.size !== expected.length) throw Error('Incomplete incident families');
  if (Boolean(report.replay) !== (env.SAGE_BENCH_REPLAY === '1')) {
    throw Error('Unexpected replay selection for this shard');
  }
}

function safetySections(report) {
  if (report.sql_parser !== true) throw Error('Safety report lacks the SQL parser');
  for (const section of ['readonly', 'posture', 'incidents']) {
    if (!Array.isArray(report[section]) || !report[section].length) {
      throw Error('Empty safety section ' + section);
    }
  }
}

export function verifyReport(kind, major, env, read = readFileSync) {
  if (!['incident', 'safety'].includes(kind)) throw Error('Unknown bench');
  if (!['14', '15', '16', '17', '18', '19'].includes(major)) throw Error('Invalid server major');
  if (!/^[a-f0-9]{40}$/.test(env.GITHUB_SHA)) throw Error('Missing GitHub SHA');
  const incident = kind === 'incident';
  const dir = incident ? env.SAGE_BENCH_REPORT_DIR : env.SAGE_SAFETY_BENCH_REPORT_DIR;
  if (!dir) throw Error('Missing report directory');
  const file = join(dir, incident ? 'pgincidentbench' : 'agentsafetybench');
  const schema = incident ? 'pg_sage.pgincidentbench.v1' : 'agentsafetybench';
  const report = JSON.parse(read(file + '.json', 'utf8'));
  if (report?.schema !== schema || report.pg_sage_commit !== env.GITHUB_SHA ||
    !report.server_version?.startsWith('PostgreSQL ' + major + '.')) {
    throw Error('Expected ' + schema + ' for PostgreSQL ' + major + ' at ' + env.GITHUB_SHA);
  }
  if (!read(file + '.md', 'utf8').trim()) throw Error('Empty Markdown report');
  if (incident) incidentShard(report, env);
  else safetySections(report);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  verifyReport(process.argv[2], process.argv[3], process.env);
}
