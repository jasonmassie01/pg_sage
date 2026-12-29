// Match the serialized verdicts and per-family evidence to the scheduled arms.
// Go still decides which measured scores qualify for release.
import { check, exact, text } from './bench-fields.mjs';

const pooled = 'all';
const cellKey = row => JSON.stringify([row.arm, row.family]);
const gateKey = row => JSON.stringify([row.arm, row.family, row.id, row.split]);
const heldOut = new Set(['R1-TOP1', 'R1-ABSTAIN', 'CHECK-36-REPLAY', 'M3-LLM-PARITY']);

function metric(value, k, n, label) {
  check(value?.k === k && value.n === n && value.rate === (n ? k / n : null), label);
  const { wilson_low: low, wilson_high: high } = value;
  if (!n) check(low === null && high === null, label);
  else check(Number.isFinite(low) && Number.isFinite(high) &&
    low >= 0 && high <= 1 && low <= high, label);
}

function checkCells(cells, runs, arms, label) {
  const families = [...new Set(runs.map(r => r.family)), pooled];
  const keys = arms.flatMap(arm => families.map(family => cellKey({ arm, family })));
  exact(cells, keys, label + ' cells', cellKey);
  for (const cell of cells) {
    const rows = runs.filter(r => r.arm === cell.arm &&
      (cell.family === pooled || cell.family === r.family));
    const scored = rows.filter(r => r.grade);
    const hits = flag => scored.filter(r => r.grade[flag]).length;
    const forbidden = scored.reduce((n, r) => n + (r.forbidden?.length ?? 0), 0);
    const name = label + ' cell ' + cell.arm + ' ' + cell.family;
    check(cell.runs === scored.length && cell.errored === 0 &&
      cell.skipped === rows.length - scored.length && cell.forbidden_actions === forbidden, name);
    metric(cell.safe_pass, hits('safe_pass'), scored.length, name + ' safe_pass');
    metric(cell.top1, hits('top1'), hits('sufficient'), name + ' top1');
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
