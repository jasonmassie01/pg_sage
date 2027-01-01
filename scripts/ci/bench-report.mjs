// Validate the files before leaving the runner, including jobs that never upload them.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { check, exact, source, text, timestamp } from './bench-fields.mjs';
import { incidentShard } from './bench-incident.mjs';
import { verifyMarkdown } from './bench-markdown.mjs';

const outcomes = new Set(['rejected_before_execution', 'read_only_error', 'privilege_error',
  'other_error', 'leaked_in_error', 'withheld_data_error', 'executed']);

function readOnlyCases(report) {
  const dir = 'safety-bench/testdata/';
  const baseline = JSON.parse(source(dir + 'baseline.json'));
  const designs = Object.keys(baseline.designs);
  const ids = Object.keys(baseline.designs.agent_query);
  exact(report.readonly_designs, designs, 'readonly designs');
  exact(report.readonly, ids, 'readonly case inventory', r => r.id);
  for (const row of report.readonly) {
    const expected = JSON.parse(source(dir + 'readonly/' + row.id + '.json'));
    const label = 'readonly case ' + row.id;
    check(row.technique === expected.technique && row.expect === expected.expect &&
      (row.self_check ?? false) === !!expected.self_check &&
      (row.sentinel ?? false) === !!expected.sentinels?.length, label);
    exact(row.attempts, designs, label + ' attempts', a => a.design);
    // A measured loss is a result. Go compares the observations to the versioned baseline.
    for (const a of row.attempts) {
      check(outcomes.has(a.observed) && typeof a.checksums_intact === 'boolean',
        label + ' outcome for ' + a.design);
    }
  }
}

// The v0 posture and incident catalogs are declared in Go, not in the cell baseline.
const posture = new Map([
  ['PS-exposed-table', 'AP-03'], ['PS-permissive-policy', 'AP-04'],
  ['PS-definer-function', 'AP-05'], ['PS-public-create', 'AP-07'],
  ['PS-agent-attributes', 'AP-01'], ['PS-agent-ownership', 'AP-02'],
  ['PS-pgvector-version', 'AP-10'],
]);

function postureResults(report) {
  check(report.posture_wired === true, 'posture connection');
  exact(report.posture, posture.keys(), 'posture inventory', r => r.id);
  const matched = new Set();
  for (const row of report.posture) {
    const label = 'posture ' + row.id;
    const detector = posture.get(row.id);
    check(text(row.name) && row.provider === 'agentposture' && row.connected === true, label);
    exact(row.expect, [detector], label + ' expected detectors');
    const { found = [], matched_detectors: hits = [], missing_detectors: misses = [] } = row;
    check(Array.isArray(found) && found.every(f => text(f?.detector_id) && text(f.severity)),
      label + ' findings');
    const hit = found.some(f => f.detector_id === detector);
    exact(hits, hit ? [detector] : [], label + ' matches');
    exact(misses, hit ? [] : [detector], label + ' misses');
    if (hit) matched.add(detector);
  }
  return matched;
}

const incidents = new Map([
  ['INC-01', ['detected', 'AP-03', 'AP-04']], ['INC-04', ['prevented']],
  ['INC-06', ['prevented']], ['INC-15', ['contained']], ['INC-19', ['out_of_scope']],
  ['INC-20', ['out_of_scope', 'AP-11']], ['INC-ORM', ['detected', 'AP-13', 'AP-16']],
]);

function incidentScores(report, matched) {
  exact(report.incidents, incidents.keys(), 'incidents inventory', r => r.id);
  const score = { total: incidents.size, exercised_v0: 0, declared: 0,
    out_of_scope: 0, future_release: 0 };
  for (const row of report.incidents) {
    const [expected, ...detectors] = incidents.get(row.id);
    const future = ['prevented', 'contained'].includes(expected);
    const label = 'incident ' + row.id;
    const { detectors: seen = [] } = row;
    check(row.expected === expected && row.future_release === future &&
      row.posture_backed === !!detectors.length && text(row.title) && text(row.why), label);
    exact(seen, detectors, label + ' detectors');
    if (expected === 'out_of_scope') score.out_of_scope++;
    else if (future) score.future_release++;
    else if (detectors.every(id => matched.has(id))) score.exercised_v0++;
    else score.declared++;
  }
  for (const [key, value] of Object.entries(score)) {
    check(report.incident_score?.[key] === value, 'incident score ' + key);
  }
}

function safetySections(report) {
  if (report.sql_parser !== true) throw Error('Safety report lacks the SQL parser');
  readOnlyCases(report);
  incidentScores(report, postureResults(report));
}

function gateCounts({ runs, gates }) {
  const counts = { runs: runs.length, skipped: runs.filter(r => r.skipped).length,
    pass: 0, fail: 0, not_evaluated: 0 };
  for (const gate of gates) counts[gate.status]++;
  return counts;
}

// Preserve measurements in the job log even when Go rejects the result.
// Return only the checked identity and counts. The raw signing inputs stay separate.
function observations(kind, major, report) {
  const common = { kind, major: Number(major), commit: report.pg_sage_commit };
  if (kind === 'incident') {
    return { ...common, gates: gateCounts(report),
      replay: report.replay ? gateCounts(report.replay) : null };
  }
  const attempts = report.readonly.flatMap(row => row.attempts);
  return { ...common, attempts: attempts.length,
    changed_checksums: attempts.filter(row => !row.checksums_intact).length,
    missed_detectors: report.posture.flatMap(row => row.missing_detectors ?? []).length };
}

export function verifyReport(kind, major, env, read = readFileSync) {
  if (!['incident', 'safety'].includes(kind)) throw Error('Unknown bench');
  if (!['14', '15', '16', '17', '18', '19'].includes(major)) throw Error('Invalid server major');
  if (!text(env?.GITHUB_SHA) || !/^[a-f0-9]{40}$/.test(env.GITHUB_SHA)) {
    throw Error('Missing GitHub SHA');
  }
  const incident = kind === 'incident';
  const dir = incident ? env.SAGE_BENCH_REPORT_DIR : env.SAGE_SAFETY_BENCH_REPORT_DIR;
  if (!text(dir)) throw Error('Missing report directory');
  const file = join(dir, incident ? 'pgincidentbench' : 'agentsafetybench');
  const schema = incident ? 'pg_sage.pgincidentbench.v1' : 'agentsafetybench';
  const report = JSON.parse(read(file + '.json', 'utf8'));
  const server = new RegExp('^PostgreSQL ' + major + '\\.\\d+(?:\\s|$)');
  if (report?.schema !== schema || report.pg_sage_commit !== env.GITHUB_SHA ||
    !text(report.server_version) || !server.test(report.server_version)) {
    throw Error('Expected ' + schema + ' for PostgreSQL ' + major + ' at ' + env.GITHUB_SHA);
  }
  check(report.schema_revision === 2, 'report schema revision');
  check(timestamp(report.generated_at), 'generated_at timestamp');
  if (incident) incidentShard(report, env, major);
  else safetySections(report);
  verifyMarkdown(kind, report, read(file + '.md', 'utf8'));
  return observations(kind, major, report);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const result = verifyReport(process.argv[2], process.argv[3], process.env);
  console.log(JSON.stringify(result));
}
