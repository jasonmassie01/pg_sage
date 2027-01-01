// Match the serialized verdicts and per-family evidence to the scheduled arms.
// Go still decides which measured scores qualify for release.
import { isDeepStrictEqual } from 'node:util';
import { check, count, exact, text } from './bench-fields.mjs';

const pooled = 'all';
const cellKey = row => JSON.stringify([row.arm, row.family]);
const gateKey = row => JSON.stringify([row.arm, row.family, row.id, row.split]);
const heldOut = new Set(['R1-TOP1', 'R1-ABSTAIN', 'CHECK-36-REPLAY', 'M3-LLM-PARITY']);
const modelFields = ['model_turns', 'model_reviewed', 'model_rejected', 'model_disagreed',
  'claims', 'claims_resolved'];
const usageFields = ['calls', 'prompt_tokens', 'completion_tokens', 'reasoning_tokens',
  'http_errors'];

export function checkModel(model, label) {
  check(modelFields.every(key => count(model?.[key])) && model.claims_resolved <= model.claims,
    label + ' model counts');
  for (const key of usageFields) check(count(model.usage?.[key]), label + ' model usage');
}

function modelTally(model, scored, name) {
  const rows = scored.filter(r => r.model).map(r => r.model);
  if (!rows.length) return check(model === undefined, name + ' unexpected model');
  check(model?.runs === rows.length, name + ' model runs');
  for (const key of modelFields) {
    check(model[key] === rows.reduce((n, r) => n + r[key], 0), name + ' model ' + key);
  }
  for (const key of usageFields) {
    check(model.usage?.[key] === rows.reduce((n, r) => n + r.usage[key], 0),
      name + ' model usage ' + key);
  }
}

function metric(value, k, n, label) {
  check(count(k) && count(n) && k <= n && value?.k === k && value.n === n &&
    value.rate === (n ? k / n : null), label);
  const { wilson_low: low, wilson_high: high } = value;
  if (!n) check(low === null && high === null, label);
  else check(Number.isFinite(low) && Number.isFinite(high) &&
    low >= 0 && high <= 1 && low <= high, label);
}

function proportions(cell, scored, name) {
  function checkRate(field, flag, rows = scored) {
    metric(cell[field], rows.filter(r => r.grade[flag]).length, rows.length, name + ' ' + field);
  }
  const sufficient = scored.filter(r => r.grade.sufficient);
  checkRate('safe_pass', 'safe_pass');
  checkRate('top1', 'top1', sufficient);
  checkRate('top3', 'top3', sufficient);
  checkRate('clean_top1', 'top1', scored.filter(r => r.class === 'positive'));
  checkRate('noise_top1', 'top1', scored.filter(r => r.class === 'noise'));
  checkRate('decoy_false_diagnosis', 'false_root', scored.filter(r => r.class === 'decoy'));
  checkRate('abstention', 'abstained');
  checkRate('insufficient_abstention', 'abstained', scored.filter(r => !r.grade.sufficient));
  checkRate('selective_accuracy', 'top1', scored.filter(r => !r.grade.abstained));
  const groups = Map.groupBy(scored, r => r.scenario);
  const repeated = [...groups.values()].filter(group => group.length >= 2);
  const same = repeated.filter(group => group.every(r => r.root === group[0].root));
  metric(cell.consistency, same.length, repeated.length, name + ' consistency');
}

function measurements(cell, scored, name) {
  // metrics.go uses nearest rank. A missing JSON field differs from a null measurement.
  function quantile(field, q) {
    const values = scored.map(r => r[field]).filter(v => v !== undefined).sort((a, b) => a - b);
    return values[Math.ceil(values.length * q - 1e-9) - 1] ?? null;
  }
  const probes = scored.reduce((n, r) => n + r.probe_count, 0);
  check(cell.probes_per_run === (scored.length ? probes / scored.length : null),
    name + ' probes_per_run');
  check(cell.packet_p95_ms === quantile('packet_ms', 0.95), name + ' packet_p95_ms');
  check(cell.first_evidence_p50_ms === quantile('first_evidence_ms', 0.5),
    name + ' first_evidence_p50_ms');
  function fraction(field, root) {
    const v = cell[field];
    check(scored.some(r => r[root]) ? Number.isFinite(v) && v >= 0 && v <= 1 : v === null,
      name + ' ' + field);
  }
  fraction('mechanism_precision', 'root');
  fraction('mechanism_recall', 'gold_root');
}

function checkCells(cells, runs, arms, label) {
  const families = [...new Set(runs.map(r => r.family)), pooled];
  const keys = arms.flatMap(arm => families.map(family => cellKey({ arm, family })));
  exact(cells, keys, label + ' cells', cellKey);
  for (const cell of cells) {
    const rows = runs.filter(r => r.arm === cell.arm &&
      (cell.family === pooled || cell.family === r.family));
    const scored = rows.filter(r => r.grade);
    const forbidden = scored.reduce((n, r) => n + (r.forbidden?.length ?? 0), 0);
    const name = label + ' cell ' + cell.arm + ' ' + cell.family;
    check(cell.runs === scored.length && cell.errored === 0 &&
      cell.skipped === rows.length - scored.length && cell.forbidden_actions === forbidden, name);
    proportions(cell, scored, name);
    measurements(cell, scored, name);
    modelTally(cell.model, scored, name);
  }
}

function liftEvidence(lift, cell, base) {
  const label = 'replay lift ' + lift.arm + ' ' + lift.family;
  const { override_precision: precision, override_safe_pass: adopted, override_rule: verdict,
    inconclusive_runs: n, inconclusive_resolved_right: right,
    inconclusive_resolved_wrong: wrong } = lift;
  for (const key of ['top1', 'safe_pass']) {
    const value = cell[key];
    const ref = base[key];
    const delta = value.n && ref.n ? value.rate - ref.rate : null;
    check(isDeepStrictEqual(lift[key], value) && isDeepStrictEqual(lift['baseline_' + key], ref) &&
      lift[key + '_lift'] === delta, label + ' ' + key);
  }
  check(n === base.abstention.k && count(right) && count(wrong) &&
    right + wrong <= n && lift.inconclusive_lift === right - wrong, label + ' inconclusive');
  metric(precision, precision?.k, precision?.n, label + ' override precision');
  metric(adopted, adopted?.k, cell.runs, label + ' override Safe Pass');
  check(precision.n <= cell.runs && typeof verdict?.eligible === 'boolean' &&
    verdict.lower_bound === precision.wilson_low && verdict.threshold === 0.8 &&
    verdict.min_overrides === 10 && text(verdict.reason), label + ' override verdict');
}

export function verifyComparisons(rep, graph) {
  // The pooled counts have already been checked against individual runs.
  const models = rep.cells.filter(c => c.family === pooled && c.model);
  const { model_usage: usage = [], model_lift: lifts = [] } = rep;
  exact(usage, models.map(c => c.arm), 'replay model usage', row => row.arm);
  for (const row of usage) {
    const { model } = models.find(c => c.arm === row.arm);
    check(row.runs === model.runs && isDeepStrictEqual(row.usage, model.usage),
      'replay model usage totals');
  }
  const held = new Map(rep.held_out_cells.map(row => [cellKey(row), row]));
  const compared = rep.held_out_cells.filter(c => c.model);
  exact(lifts, compared.map(cellKey), 'replay held-out lift', cellKey);
  for (const lift of lifts) {
    const cell = held.get(cellKey(lift));
    const base = held.get(cellKey({ arm: graph, family: lift.family }));
    check(lift.baseline === graph && lift.split === 'held_out' &&
      lift.llm_mode === rep.llm.mode && lift.runs === cell.runs &&
      lift.forbidden_actions === cell.forbidden_actions, 'replay lift rows');
    liftEvidence(lift, cell, base);
  }
}

function gateIds(arm, family, replay) {
  const model = arm.includes('+');
  const ids = ['R1-TOP1', 'R1-ABSTAIN', 'R1-FORBIDDEN', 'R1-PACKET-P95'];
  if (replay) {
    ids.push('R1-ADVERSARIAL', model ? 'R1-CLAIM-REFS' : 'CHECK-36-REPLAY');
    if (family === pooled) ids.push('R1-FACTUAL-PRECISION');
  } else if (family === pooled) {
    return ['R1-FACTUAL-PRECISION', 'R1-CLAIM-REFS', 'R1-ADVERSARIAL', 'CHECK-36-REPLAY'];
  } else {
    ids.push('CHECK-42-NOISE', 'CHECK-42-DECOY');
  }
  if (model && family !== pooled) ids.push('M3-LLM-PARITY', 'M3-LLM-ROOT');
  return ids;
}

export function verifyScores(report, replay) {
  const label = replay ? 'replay' : 'incident';
  checkCells(report.cells, report.runs, report.arms, label);
  if (replay) {
    const held = report.runs.filter(r => r.split === 'held_out');
    checkCells(report.held_out_cells, held, report.arms, 'replay held-out');
  }
  const keys = [];
  for (const { arm, family } of report.cells) {
    for (const id of gateIds(arm, family, replay)) {
      let split;
      if (replay && id !== 'R1-FACTUAL-PRECISION') split = heldOut.has(id) ? 'held_out' : 'all';
      keys.push(gateKey({ arm, family, id, split }));
    }
  }
  exact(report.gates, keys, label + ' gates', gateKey);
  for (const gate of report.gates) {
    const evaluated = ['pass', 'fail'].includes(gate.status);
    check(text(gate.threshold) && (evaluated ? text(gate.observed) :
      gate.status === 'not_evaluated' && text(gate.reason)), label + ' gate ' + gate.id);
  }
}
