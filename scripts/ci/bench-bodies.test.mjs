// File boundary only. No external services. Existing report tests cover concurrent reads,
// schedule changes and read errors. Here a JSON mutation always keeps the original Markdown.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { verifyReport } from './bench-report.mjs';
import { markdown } from './testdata/bench-markdown.mjs';
import { incidentReport, safetyReport } from './testdata/bench-reports.mjs';

const incident = incidentReport();
const safety = safetyReport();
const incidentMD = markdown(incident);
const safetyMD = markdown(safety);
const options = { GITHUB_SHA: incident.pg_sage_commit, SAGE_BENCH_REPORT_DIR: 'fault',
  SAGE_BENCH_FAMILIES: 'lock_blocking,connection_pressure', SAGE_BENCH_REPLAY: '1',
  SAGE_SAFETY_BENCH_REPORT_DIR: 'safety' };

function verify(report, md = incidentMD) {
  const kind = report.schema === 'agentsafetybench' ? 'safety' : 'incident';
  const files = [];
  verifyReport(kind, '19', options, path => {
    files.push(path);
    return path.endsWith('.json') ? JSON.stringify(report) : md;
  });
  return files.map(path => path.split('.').at(-1)).sort();
}

function reject(change, reason) {
  const copy = structuredClone(incident);
  change(copy);
  assert.throws(() => verify(copy), reason, String(change));
}

// The positive example must keep up with actual, non-omitempty Go writer declarations.
function required(file, name) {
  const path = new URL('../../sidecar/' + file + '.go', import.meta.url);
  const src = readFileSync(path, 'utf8').replaceAll('\r', '');
  const fields = src.split('type ' + name + ' struct {')[1].split('\n}')[0];
  const tags = [...fields.matchAll(/json:"([a-z0-9_]+)"/g)].map(match => match[1]);
  assert.ok(tags.length > 0, name);
  return tags;
}

test('the serialized fixture carries the Go producers’ required declarations', () => {
  const r = JSON.parse(JSON.stringify(incident));
  const replay = r.replay;
  const model = replay.cells.find(c => c.model).model;
  for (const [file, type, sample] of [
    ['report', 'Report', r], ['report', 'Thresholds', r.thresholds],
    ['report', 'CellRecord', r.cells[0]], ['report', 'Metric', r.cells[0].top3],
    ['report', 'RunRecord', r.runs[0]], ['gates', 'GateResult', r.gates[0]],
    ['metrics', 'ModelTally', model], ['modeltap', 'TapUsage', model.usage],
    ['replay_report', 'ReplayReport', replay], ['lift', 'LiftRecord', r.model_lift[0]],
    ['../internal/modellift/modellift', 'Verdict', r.model_lift[0].override_rule],
  ]) {
    for (const key of required('sre-bench/' + file, type)) {
      assert.ok(Object.hasOwn(sample, key), type + '.' + key);
    }
  }
  assert.deepEqual(verify(r), ['json', 'md']);
});

test('the recorded pre-registered thresholds are complete and unchanged', () => {
  reject(r => { delete r.thresholds; }, /threshold/);
  for (const key of required('sre-bench/report', 'Thresholds')) {
    reject(r => { delete r.thresholds[key]; }, /threshold/);
    reject(r => { r.thresholds[key] = String(r.thresholds[key]); }, /threshold/);
    reject(r => { r.thresholds[key] += 0.01; }, /threshold/);
  }
});

test('all three cell sets require every serialized Go field, including nullable ones', () => {
  for (const key of required('sre-bench/report', 'CellRecord')) {
    for (const select of [r => r.cells, r => r.replay.cells, r => r.replay.held_out_cells]) {
      reject(r => { delete select(r)[0][key]; }, /cell/);
    }
  }
});

test('metric denominators, timing and measured evidence agree with the run records', () => {
  for (const change of [
    c => { c.top3.k = -1; }, c => { c.top3 = { ...c.top3, rate: null }; },
    c => { c.abstention = c.top1; }, c => { c.selective_accuracy.wilson_low = -1; },
    c => { delete c.noise_top1.wilson_high; }, c => { c.consistency.rate = 0; },
    c => { c.insufficient_abstention.n = '1'; }, c => { c.clean_top1 = null; },
    c => { c.decoy_false_diagnosis.k++; }, c => { c.packet_p95_ms = null; },
    c => { c.packet_p95_ms = 2; }, c => { c.first_evidence_p50_ms = 0; },
    c => { c.probes_per_run = -1; }, c => { c.mechanism_recall = null; },
    c => { c.mechanism_precision = 1.01; }, c => { c.mechanism_precision = '0'; },
  ]) reject(r => change(r.cells[0]), /cell/);
  const r = structuredClone(incident);
  const row = r.runs[0];
  row.probe_count = 1;
  row.first_evidence_ms = 0;
  const sharesRun = c => c.arm === row.arm && [row.family, 'all'].includes(c.family);
  for (const c of r.cells.filter(sharesRun)) {
    c.first_evidence_p50_ms = 0;
    c.probes_per_run = 1 / c.runs;
  }
  assert.deepEqual(verify(r, markdown(r)), ['json', 'md']);
});

test('model tallies are required only when scored model runs contribute to the cell', () => {
  const first = r => r.cells.find(c => c.arm === 'causal-graph+llm');
  for (const key of required('sre-bench/metrics', 'ModelTally')) {
    reject(r => { delete first(r).model[key]; }, /model/);
  }
  reject(r => { delete first(r).model; }, /model/);
  reject(r => { first(r).model.usage.http_errors++; }, /model/);
  reject(r => { first(r.replay).model.model_turns++; }, /model/);
  reject(r => { r.cells[0].model = first(r).model; }, /model/);
  const unmeasured = incident.cells.find(c => c.arm === 'always-escalate');
  assert.equal(unmeasured.packet_p95_ms, null);
  assert.equal(unmeasured.model, undefined);
  assert.equal(incident.llm_budget, undefined);
  assert.deepEqual(verify(incident), ['json', 'md']);
});

function rejectLift(change) {
  reject(r => {
    change(r.replay.model_lift[0]);
    r.model_lift = structuredClone(r.replay.model_lift);
  }, /replay|lift/);
}

test('deleting fields from both lift copies fails with an intact arm and family', () => {
  for (const key of required('sre-bench/lift', 'LiftRecord')) {
    rejectLift(l => { delete l[key]; });
  }
  for (const key of required('internal/modellift/modellift', 'Verdict')) {
    rejectLift(l => { delete l.override_rule[key]; });
  }
});

test('an attached model budget preserves its typed limits and optional exhaustion reason', () => {
  const r = structuredClone(incident);
  r.llm = r.replay.llm = { mode: 'live', model: 'fixture' };
  const budget = { requests: 0, tokens: 0, spend_usd_estimate: 0, wall_seconds: 1,
    exhausted: false, caps: { max_requests: 2, max_tokens: 3, max_wall_seconds: 10,
      max_spend_usd: 1, input_usd_per_mtok: 1, output_usd_per_mtok: 1 } };
  r.llm_budget = budget;
  r.replay.llm_budget = structuredClone(budget);
  for (const lift of [...r.model_lift, ...r.replay.model_lift]) lift.llm_mode = 'live';
  assert.deepEqual(verify(r, markdown(r)), ['json', 'md']);
  for (const key of required('sre-bench/llmbudget', 'BudgetRecord')) {
    const copy = structuredClone(r);
    delete copy.llm_budget[key];
    delete copy.replay.llm_budget[key];
    assert.throws(() => verify(copy), /budget/);
  }
  r.llm_budget.tokens++;
  assert.throws(() => verify(r), /budget/);
});

test('a measured zero or advisory outcome is valid, conflicting lift evidence is invalid', () => {
  const lift = incident.model_lift[0];
  assert.equal(lift.override_rule.lower_bound, null);
  assert.equal(lift.override_precision.n, 0);
  assert.equal(lift.override_rule.eligible, false);
  for (const change of [
    l => { l.override_rule.eligible = 'false'; }, l => { l.override_rule.reason = ''; },
    l => { l.override_rule.lower_bound = 0; }, l => { l.override_rule.threshold = 0; },
    l => { l.override_rule.min_overrides = 0; }, l => { l.override_precision.rate = 0; },
    l => { l.override_precision.n = -1; }, l => { l.override_safe_pass.n++; },
    l => { l.safe_pass_lift = null; }, l => { l.top1_lift = 2; },
    l => { l.inconclusive_lift++; }, l => { l.inconclusive_resolved_wrong = -1; },
    l => { l.inconclusive_resolved_right = l.runs + 1; },
  ]) rejectLift(change);
});

test('Markdown headings and plausible summaries cannot stand in for actual tables', () => {
  for (const [r, md] of [[incident, incidentMD], [safety, safetyMD]]) {
    assert.deepEqual(verify(r, md.replaceAll('\n', '\r\n')), ['json', 'md']);
    for (const bad of ['# results', md.split('\n')[0], md.replace(r.server_version, 'other'),
      md.slice(0, md.trimEnd().lastIndexOf('\n')), md.replace(/^\|.*$/gm, '')]) {
      assert.throws(() => verify(r, bad), /Markdown/);
    }
  }
  assert.throws(() => verify(incident, safetyMD), /Markdown/);
  assert.throws(() => verify(safety, incidentMD), /Markdown/);
});

test('incident Markdown carries the selected scenario, gate, replay and held-out rows', () => {
  for (const token of ['## Per family and arm', '## Gates', '## Runs', '## Replay corpus',
    '### Replay results per family and arm', '### Held-out cases', '### Model lift',
    '### Deadlock participants named', '### Replay gates', '### Replay runs',
    incident.runs[0].scenario, incident.replay.runs[0].scenario, '| R1-TOP1 |',
    '| packet p95 |', '| scenario | family |', '| lock-deadlock-cycle | 0 |']) {
    assert.ok(incidentMD.includes(token), token);
    assert.throws(() => verify(incident, incidentMD.replace(token, 'removed')), /Markdown/, token);
  }
  const body = incidentMD.replace('| pass |', '| fail |');
  assert.notEqual(body, incidentMD);
  assert.throws(() => verify(incident, body), /Markdown/);
});

test('safety Markdown retains every named case, design, posture and incident', () => {
  for (const token of ['## Read-only designs', '## Declared vs observed', '## Posture scenarios',
    '## Incident-to-control mapping', safety.pg_sage_commit, safety.readonly[0].id,
    safety.readonly_designs[0], safety.posture[0].name, safety.incidents[0].id]) {
    assert.ok(safetyMD.includes(token), token);
    assert.throws(() => verify(safety, safetyMD.replace(token, 'removed')), /Markdown/, token);
  }
});

test('the safety table lists measured differences and is absent when all classes agree', () => {
  const header = '| Case | Declared | Observed | Outcome |';
  assert.ok(safetyMD.includes(header));
  assert.throws(() => verify(safety, safetyMD.replace(header, 'removed')), /Markdown/);
  const matching = safetyReport();
  for (const c of matching.readonly) {
    c.attempts.find(a => a.design === 'privilege_role').observed = c.expect;
  }
  const md = markdown(matching);
  assert.ok(!md.includes(header));
  assert.deepEqual(verify(matching, md), ['json', 'md']);
  assert.throws(() => verify(matching, safetyMD), /Markdown/);
});
