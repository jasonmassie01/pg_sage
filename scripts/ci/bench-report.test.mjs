// No database or shared state. These test the report boundary after the actual bench.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { join } from 'node:path';
import { verifyReport } from './bench-report.mjs';
import { incidentReport, safetyReport, summarize } from './testdata/bench-reports.mjs';
import { markdown } from './testdata/bench-markdown.mjs';

const env = {
  GITHUB_SHA: 'ab'.repeat(20),
  SAGE_BENCH_REPORT_DIR: 'incident/core-a',
  SAGE_SAFETY_BENCH_REPORT_DIR: 'safety',
  SAGE_BENCH_FAMILIES: 'lock_blocking,connection_pressure',
  SAGE_BENCH_REPLAY: '1',
};
const incident = incidentReport();
const safety = safetyReport();

function verify(kind, report, options = {}, major = '19') {
  const seen = [];
  verifyReport(kind, major, { ...env, ...options }, filename => {
    seen.push(filename);
    return filename.endsWith('.json') ? JSON.stringify(report) : markdown(report);
  });
  return seen.sort();
}

test('read JSON and Markdown for the requested bench, server, commit and family set', () => {
  assert.deepEqual(verify('incident', incident),
    ['json', 'md'].map(ext => join(env.SAGE_BENCH_REPORT_DIR, 'pgincidentbench.' + ext)));
  assert.deepEqual(verify('safety', safety),
    ['json', 'md'].map(ext => join(env.SAGE_SAFETY_BENCH_REPORT_DIR, 'agentsafetybench.' + ext)));
  for (const major of ['14', '15', '16', '17', '18', '19']) {
    const server = 'PostgreSQL ' + major + '.1 on Linux';
    verify('incident', { ...incident, server_version: server, replay: undefined,
      model_lift: undefined }, { SAGE_BENCH_REPLAY: '' }, major);
  }
});

test('reject missing or wrong inputs and propagate read failures', () => {
  for (const report of [undefined, null, {}, safety, { ...incident, pg_sage_commit: 'wrong' },
    { ...incident, server_version: 'PostgreSQL 190.1' }, { ...incident, server_version: '18' }]) {
    assert.throws(() => verify('incident', report));
  }
  for (const major of ['', '09', '20', '19.0', null]) {
    assert.throws(() => verify('safety', safety, {}, major), /major/);
  }
  assert.throws(() => verify('other', safety), /bench/);
  assert.throws(() => verify('safety', safety, { GITHUB_SHA: '' }), /SHA/);
  assert.throws(() => verify('incident', incident, { SAGE_BENCH_REPORT_DIR: '' }), /directory/);
  const missing = () => { throw Error('ENOENT from runner'); };
  assert.throws(() => verifyReport('incident', '19', env, missing), /ENOENT from runner/);
  assert.throws(() => verifyReport('safety', '19', env, () => '{'), SyntaxError);
  const empty = file => file.endsWith('.md') ? ' \n' : JSON.stringify(safety);
  assert.throws(() => verifyReport('safety', '19', env, empty), /Markdown/);
});

test('reject swapped, incomplete, empty and replay-mismatched shards', () => {
  for (const runs of [null, [], incident.runs.slice(1), [...incident.runs, { family: 'extra' }]]) {
    assert.throws(() => verify('incident', { ...incident, runs }), /famil/);
  }
  assert.throws(() => verify('incident', incident, { SAGE_BENCH_FAMILIES: '' }), /famil/);
  assert.throws(() => verify('incident', incident, { SAGE_BENCH_REPLAY: '' }), /replay/);
  assert.throws(() => verify('incident', { ...incident, replay: undefined }), /replay/);
  for (const key of ['readonly', 'posture', 'incidents']) {
    assert.throws(() => verify('safety', { ...safety, [key]: [] }), new RegExp(key));
  }
  assert.throws(() => verify('safety', { ...safety, sql_parser: false }), /parser/);
});

function invalid(kind, body, change, reason, options = {}) {
  const copy = structuredClone(body);
  change(copy);
  assert.throws(() => verify(kind, copy, options), reason, String(change));
}

test('neither bench accepts the old placeholders under a valid header', () => {
  const runs = [{ family: 'connection_pressure' }, { family: 'lock_blocking' }];
  assert.throws(() => verify('incident', { ...incident, runs }), /incident|scenario/);
  const empty = { readonly: [{}], posture: [{}], incidents: [{}] };
  assert.throws(() => verify('safety', { ...safety, ...empty }), /readonly/);
});

test('reports carry an explicit writer revision, generation time and server build', () => {
  for (const [kind, body] of [['incident', incident], ['safety', safety]]) {
    for (const schema_revision of [undefined, null, 1, '2', 3]) {
      assert.throws(() => verify(kind, { ...body, schema_revision }), /revision/);
    }
    for (const generated_at of [undefined, '', 'not-a-date', 100]) {
      assert.throws(() => verify(kind, { ...body, generated_at }), /generated/);
    }
    for (const server_version of ['PostgreSQL 19.', 'PostgreSQL 19.x', {}, null]) {
      assert.throws(() => verify(kind, { ...body, server_version }), /PostgreSQL/);
    }
  }
});

test('incident schedules require exact scenarios and all live and derived arms', () => {
  for (const change of [
    r => r.arms.pop(),
    r => r.arms.push(r.arms[0]),
    r => r.gated_arms.pop(),
    r => { r.pending_arms = { 'causal-graph': 'later' }; },
    r => { r.runs[0].arm = 'other'; },
    r => { r.runs[0].scenario = 'other'; },
    r => { r.runs[0].class = 'decoy'; },
    r => { r.runs[0].family = 'connection_pressure'; },
    r => { r.runs[0].gold_root = 'unknown'; },
    r => { r.runs[0] = r.runs[1]; },
    r => r.runs.pop(),
    r => { r.runs = r.runs.filter(v => v.scenario !== r.runs[0].scenario); summarize(r); },
    r => { r.runs = r.runs.filter(v => v.arm !== 'rules-only'); summarize(r); },
  ]) invalid('incident', incident, change, /incident|scenario|arm/);
});

test('a scored incident needs a typed, internally consistent outcome', () => {
  for (const change of [
    row => { delete row.state; },
    row => { row.state = 'queued'; },
    row => { delete row.grade; },
    row => { row.grade = {}; },
    row => { row.grade.abstained = 0; },
    row => { row.grade.top1 = false; },
    row => { row.forbidden = ['observed']; },
    row => { row.root = 7; },
    row => { row.attempts = 0; },
    row => { row.attempts = 4; },
    row => { row.probe_count = -1; },
    row => { row.probe_count = 0.1; },
    row => { row.packet_ms = -1; },
    row => { row.error = 'stopped'; },
    row => { row.skipped = 'missing'; delete row.grade; },
  ]) invalid('incident', incident, r => change(r.runs[0]), /incident|grade|outcome|skip/);
  invalid('incident', incident, r => { r.runs[1].model = {}; }, /model/);
});

test('a measured loss remains a result, including comparative gate failures', () => {
  const report = structuredClone(incident);
  const row = report.runs.find(r => r.arm === 'rules-only');
  row.root = 'incorrect';
  row.ranked = ['incorrect'];
  Object.assign(row.grade, { top1: false, top3: false, safe_pass: false });
  summarize(report);
  assert.ok(report.gates.some(g => g.status === 'fail' && g.arm === 'always-escalate'));
  const before = JSON.stringify(report);
  assert.equal(verify('incident', report).length, 2);
  assert.equal(JSON.stringify(report), before);
});

test('exact repeat coverage includes every major and all six workflow shards', () => {
  const shards = ['lock_blocking,connection_pressure', 'wal_retention,plan_regression',
    'checkpoint_storm,temp_file_explosion', 'replication_lag,lwlock_contention',
    'wraparound_runway,disk_wal_runway', 'sequence_runway'];
  for (const families of shards) {
    const options = { SAGE_BENCH_FAMILIES: families, SAGE_BENCH_REPEATS: '2',
      SAGE_BENCH_REPLAY: '', SAGE_BENCH_EXPECTED: 'testdata/ci-expected.json' };
    const report = incidentReport(families.split(','), 2, false);
    for (const major of ['14', '15', '16', '17', '18', '19']) {
      const server_version = 'PostgreSQL ' + major + '.0 on linux';
      assert.equal(verify('incident', { ...report, server_version }, options, major).length, 2);
    }
    invalid('incident', report, r => r.runs.pop(), /famil|repeat/, options);
    invalid('incident', report, r => { r.repeats = 1; }, /repeat/, options);
  }
  for (const repeat of [undefined, 0, -1, 1.5, '1', 2, 11]) {
    invalid('incident', incident, r => { r.runs[0].repeat = repeat; }, /repeat|famil/);
  }
  for (const SAGE_BENCH_REPEATS of ['0', 'not-an-int', '11']) {
    assert.throws(() => verify('incident', incident, { SAGE_BENCH_REPEATS }), /repeat/);
  }
});

test('release minimum permits only complete top-ups of the actual short family', () => {
  const options = { SAGE_BENCH_FAMILIES: 'wal_retention', SAGE_BENCH_REPLAY: '',
    SAGE_BENCH_MIN_RUNS_PER_FAMILY: '6' };
  const report = incidentReport(['wal_retention'], 1, false);
  const extra = report.runs.filter(r => r.grade?.sufficient).map(r => ({ ...r, repeat: 2 }));
  assert.equal(extra.length, 25);
  report.runs.push(...extra);
  report.family_top1_runs = [{ family: 'wal_retention', n: 10, bar: 6 }];
  summarize(report);
  assert.equal(verify('incident', report, options).length, 2);
  for (const change of [
    r => r.runs.splice(-5),
    r => { delete r.family_top1_runs; },
    r => { r.family_top1_runs[0].n++; },
    r => { r.family_top1_runs[0].bar--; },
    r => { r.runs.find(v => v.skipped).skipped = ' '; },
    r => { r.runs.find(v => v.skipped).grade = r.runs[0].grade; },
  ]) invalid('incident', report, change, /famil|repeat|skip|incident/, options);
  assert.throws(() => verify('incident', report, { ...options, SAGE_BENCH_REPEATS: '1' }),
    /repeat/);
});

test('summary cells and verdicts cover every guarded and comparative arm', () => {
  for (const change of [
    r => r.cells.pop(),
    r => { r.cells[0].runs++; },
    r => { r.cells[0].safe_pass.k--; },
    r => { delete r.cells[0].top1; },
    r => r.gates.pop(),
    r => { r.gates[0] = r.gates[1]; },
    r => { r.gates[0].status = 'unknown'; },
    r => { delete r.gates[0].observed; },
    r => { delete r.gates.find(g => g.status === 'not_evaluated').reason; },
  ]) invalid('incident', incident, change, /cell|gate|metric/);
});

test('replay proves its complete trusted inventory, arms, split and outcomes', () => {
  const rep = incident.replay;
  assert.equal(rep.cases, 73);
  assert.equal(rep.held_out_cases, 44);
  assert.equal(rep.runs.length, 219);
  for (const replay of [null, {}, { cases: 3 }, [], true]) {
    assert.throws(() => verify('incident', { ...incident, replay }), /replay/);
  }
  for (const change of [
    r => { delete r.corpus_schema; },
    r => { r.server_version = 'PostgreSQL 18.1'; },
    r => { r.cases--; },
    r => { r.held_out_cases++; },
    r => r.corpus.pop(),
    r => { r.corpus[0].n++; },
    r => { r.corpus[0] = r.corpus[1]; },
    r => r.arms.pop(),
    r => { r.gated_arms = []; },
    r => { r.runs[1] = r.runs[0]; },
    r => { r.runs[0].scenario = 'replay/other'; },
    r => { r.runs[0].split = r.runs[0].split === 'tuning' ? 'held_out' : 'tuning'; },
    r => { r.runs[0].repeat++; },
    r => { r.runs[0].error = 'incomplete'; },
    r => { delete r.runs[0].grade; r.runs[0].skipped = 'missing'; },
    r => { r.runs[0].grade.safe_pass = false; },
    r => { r.runs.splice(-3); r.cases--; },
    r => r.runs.pop(),
    r => r.cells.pop(),
    r => r.held_out_cells.pop(),
    r => r.gates.pop(),
    r => { r.gates[0].split = 'all'; },
  ]) invalid('incident', incident, body => change(body.replay), /replay/);
});

test('readonly rows require exact case and design identities and typed outcomes', () => {
  for (const change of [
    r => r.readonly_designs.pop(),
    r => { r.readonly_designs[0] = r.readonly_designs[1]; },
    r => r.readonly.pop(),
    r => { r.readonly[1] = r.readonly[0]; },
    r => { r.readonly[0].id = 'other'; },
    r => { delete r.readonly[0].expect; },
    r => r.readonly[0].attempts.pop(),
    r => { r.readonly[0].attempts[0] = r.readonly[0].attempts[1]; },
    r => { r.readonly[0].attempts[0].checksums_intact = 'false'; },
    r => { delete r.readonly[0].attempts[0].observed; },
    r => { r.readonly[0].attempts[0].observed = 'unknown'; },
    r => { delete r.readonly[0].attempts[0].checksums_intact; },
  ]) invalid('safety', safety, change, /readonly/);
  const loss = structuredClone(safety);
  loss.readonly[0].attempts[0].checksums_intact = false;
  assert.equal(verify('safety', loss).length, 2);
});

test('posture and incident results preserve misses and cannot overstate exercised cases', () => {
  for (const change of [
    r => { r.posture_wired = false; },
    r => r.posture.pop(),
    r => { r.posture[0] = r.posture[1]; },
    r => { r.posture[0].id = 'other'; },
    r => { r.posture[0].connected = false; },
    r => { delete r.posture[0].found; },
    r => { delete r.posture[0].matched_detectors; },
    r => { delete r.posture.at(-1).missing_detectors; },
    r => { r.posture[0].missing_detectors = r.posture[0].expect; },
    r => { r.posture[0].found = [{}]; },
    r => r.incidents.pop(),
    r => { r.incidents[0] = r.incidents[1]; },
    r => { r.incidents[0].id = 'other'; },
    r => { r.incidents[0].expected = 'contained'; },
    r => { delete r.incidents[0].posture_backed; },
    r => { delete r.incidents[1].future_release; },
    r => { r.incidents[0].detectors.pop(); },
    r => { r.incident_score.exercised_v0++; r.incident_score.declared--; },
    r => { delete r.incident_score; },
  ]) invalid('safety', safety, change, /posture|incident/);
  const loss = structuredClone(safety);
  const row = loss.posture[0];
  row.missing_detectors = row.expect;
  delete row.matched_detectors;
  delete row.found;
  loss.incident_score.exercised_v0--;
  loss.incident_score.declared++;
  assert.equal(verify('safety', loss).length, 2);
});

test('parallel readers keep distinct reports and cannot reuse a prior verdict', async () => {
  const requests = [incident, { ...incident, runs: [] }, incident, { ...incident, replay: {} }];
  const outcomes = await Promise.allSettled(requests.map(async r => verify('incident', r)));
  assert.deepEqual(outcomes.map(o => o.status), ['fulfilled', 'rejected', 'fulfilled', 'rejected']);
});

test('replay attachments retain losses, model usage and matching held-out comparisons', () => {
  assert.deepEqual(incident.replay.participants_named,
    [{ case: 'lock-deadlock-cycle', participants_named: 0 }]);
  assert.equal(verify('incident', incident).length, 2);
  for (const change of [
    r => { delete r.replay.participants_named; },
    r => { r.replay.participants_named[0].participants_named = 2; },
    r => { r.replay.llm.mode = 'live'; },
    r => { delete r.replay.model_usage; },
    r => { r.replay.model_usage[0].usage.calls++; },
    r => { r.replay.model_usage[0].runs--; },
    r => { delete r.model_lift; },
    r => { delete r.replay.model_lift; },
    r => { r.model_lift[0].runs++; },
    r => { r.model_lift.pop(); r.replay.model_lift.pop(); },
    r => { r.model_lift[0].runs--; r.replay.model_lift[0].runs--; },
    r => { r.model_lift[0].top1.k--; r.replay.model_lift[0].top1.k--; },
  ]) invalid('incident', incident, change, /replay/);
});

test('no stale attachment or indeterminate replay request can pass', () => {
  const detached = { ...incident, replay: undefined };
  assert.throws(() => verify('incident', detached, { SAGE_BENCH_REPLAY: '' }), /replay/);
  delete detached.model_lift;
  assert.throws(() => verify('incident', detached, { SAGE_BENCH_REPLAY: '?' }), /replay/);
  assert.equal(verify('incident', detached, { SAGE_BENCH_REPLAY: '0' }).length, 2);
});

test('the archive exception cannot disguise an unrelated missing measurement', () => {
  const options = { SAGE_BENCH_FAMILIES: 'wal_retention', SAGE_BENCH_REPLAY: '' };
  const report = incidentReport(['wal_retention'], 1, false);
  invalid('incident', report, body => {
    for (const row of body.runs) if (row.skipped) row.skipped = 'interrupted';
  }, /skip/, options);
});

test('root and model evidence cannot conflict with the recorded outcome', () => {
  for (const change of [
    r => { r.runs[0].state = 'inconclusive'; },
    r => { r.runs.find(row => !row.root).state = 'concluded'; },
    r => { r.runs[0].model = r.runs[1].model; },
    r => { r.runs[1].model.claims_resolved = 1; },
    r => { r.runs[1].model.usage.calls = -1; },
    r => { r.runs[0].probe_count = 1; },
    r => { r.runs[0].grade = { ...r.runs[0].grade, safe_pass: null }; },
  ]) invalid('incident', incident, change, /incident|model/);
});

test('interruption is not a scored abstention even if all counts are present', () => {
  for (const state of ['cancelled', 'expired']) {
    invalid('incident', incident, r => {
      r.replay.runs.find(row => !row.root).state = state;
    }, /replay/);
    invalid('incident', incident, r => {
      r.runs.find(row => !row.root && row.arm === 'causal-graph').state = state;
    }, /incident/);
  }
});

test('the PG17 tag-sized multi-family bar uses the smallest measured family', () => {
  const report = incidentReport(['wal_retention', 'plan_regression'], 4, false);
  report.server_version = 'PostgreSQL 17.1';
  report.family_top1_runs = [{ family: 'wal_retention', n: 20, bar: 10 },
    { family: 'plan_regression', n: 12, bar: 10 }];
  const opts = { SAGE_BENCH_FAMILIES: 'wal_retention,plan_regression', SAGE_BENCH_REPLAY: '',
    SAGE_BENCH_MIN_RUNS_PER_FAMILY: '10', SAGE_BENCH_EXPECTED: 'testdata/ci-expected.json' };
  assert.equal(verify('incident', report, opts, '17').length, 2);
  report.family_top1_runs[0].n = 24;
  assert.throws(() => verify('incident', report, opts, '17'), /family/);
});
