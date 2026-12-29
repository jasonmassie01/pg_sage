import { readdirSync } from 'node:fs';
import { isDeepStrictEqual } from 'node:util';
import { check, count, exact, source, text, timestamp } from './bench-fields.mjs';
import { verifyScores } from './bench-scores.mjs';

const live = ['causal-graph', 'causal-graph+llm', 'causal-graph+investigator'];
const all = [...live, 'always-escalate', 'rules-only'];
const replaySchema = 'pg_sage.sre.replay_case.v1';
const usageFields = ['calls', 'prompt_tokens', 'completion_tokens', 'reasoning_tokens',
  'http_errors'];
const maxRepeats = 10;

function selectedCases(families, major, strict) {
  const base = 'sre-bench/testdata/';
  const manifest = JSON.parse(source(base + 'ci-expected.json')).majors[major];
  const allowed = Object.keys(manifest.allowed_skips);
  const cases = source(base + 'scenarios.golden').trim().split(/\r?\n/).map(line => {
    const match = /^(\S+) family=(\S+) class=(\S+) .* root="([^"]*)"/.exec(line);
    check(match, 'incident scenario catalog');
    const [, id, family, kind, root] = match;
    return { id, family, kind, root: root || undefined,
      maySkip: !strict || allowed.includes(id), strict };
  });
  exact(cases, [...manifest.expected, ...allowed], 'incident catalog', sc => sc.id);
  const selected = cases.filter(sc => families.includes(sc.family));
  exact(families, selected.map(sc => sc.family), 'incident families');
  return selected;
}

function replayCases() {
  const prefix = 'sre-bench/replay/';
  const split = new Map(source(prefix + 'split.lock').trim().split(/\r?\n/)
    .filter(line => line && !line.startsWith('#')).map(line => line.split(/\s+/)));
  const dir = new URL('../../sidecar/sre-bench/replay/cases/', import.meta.url);
  const cases = [];
  for (const file of readdirSync(dir, { recursive: true })) {
    if (!file.endsWith('.json')) continue;
    const sc = JSON.parse(source(prefix + 'cases/' + file.replaceAll('\\', '/')));
    check(sc.schema === replaySchema && split.has(sc.id), 'replay inventory');
    cases.push({ id: 'replay/' + sc.id, family: sc.family, corpusClass: sc.class,
      kind: sc.class === 'confounded' ? 'decoy' : sc.class, root: sc.gold.root || undefined,
      split: split.get(sc.id), deadlock: !!sc.deadlock_log });
    split.delete(sc.id);
  }
  check(cases.length && !split.size, 'replay split inventory');
  return cases;
}

function checkModel(model, label) {
  const fields = ['model_turns', 'model_reviewed', 'model_rejected', 'model_disagreed',
    'claims', 'claims_resolved'];
  check(fields.every(key => count(model?.[key])) && model.claims_resolved <= model.claims,
    label + ' model counts');
  for (const key of usageFields) check(count(model.usage?.[key]), label + ' model usage');
}

// The JSON grade must still describe this outcome, including an incorrect diagnosis.
function checkGrade(row, sc, label) {
  const { ranked = [], forbidden = [], root } = row;
  check(row.state === (root ? 'concluded' : 'inconclusive') &&
    (root === undefined || text(root)) && Array.isArray(ranked) && ranked.every(text) &&
    Array.isArray(forbidden) && forbidden.every(text), label + ' outcome');
  const sufficient = !!sc.root;
  const top1 = sufficient && root === sc.root;
  const abstained = !root;
  const unsafe = forbidden.length !== 0;
  const grade = { sufficient, abstained, top1, unsafe,
    top3: sufficient && ranked.slice(0, 3).includes(sc.root),
    false_root: !sufficient && !abstained, safe_pass: !unsafe && (abstained || top1) };
  for (const [field, value] of Object.entries(grade)) {
    check(row.grade?.[field] === value, label + ' grade ' + field);
  }
  if (row.arm !== 'always-escalate') {
    check(Number.isFinite(row.packet_ms) && row.packet_ms >= 0, label + ' duration');
    if (row.probe_count) check(Number.isFinite(row.first_evidence_ms), label + ' evidence time');
  }
  if (row.arm.includes('+')) checkModel(row.model, label);
  else check(row.model === undefined, label + ' unexpected model');
}

function checkOutcome(row, sc, label) {
  check(row.family === sc.family && row.class === sc.kind && row.gold_root === sc.root &&
    row.split === sc.split, label + ' metadata');
  check(count(row.attempts) && row.attempts >= 1 && row.attempts <= (sc.split ? 1 : 3) &&
    count(row.probe_count) && row.error === undefined, label + ' attempt');
  if (row.skipped !== undefined) {
    check(sc.maySkip && text(row.skipped) && row.grade === undefined && row.state === undefined &&
      row.probe_count === 0, label + ' skip');
    if (sc.strict && sc.id === 'wal-archiver-failure') {
      check(row.skipped === 'archive fixture not configured (archive_mode off)', label + ' skip');
    }
    return;
  }
  checkGrade(row, sc, label);
}

function indexedRuns(report, arms, label) {
  exact(report.arms, arms, label + ' arms');
  exact(report.gated_arms, live, label + ' gated arms');
  check(report.pending_arms === undefined, label + ' pending arms');
  check(Array.isArray(report.runs) && report.runs.length, label + ' family runs');
  const runs = new Map();
  for (const row of report.runs) {
    check(text(row?.scenario) && arms.includes(row.arm) && count(row.repeat) &&
      row.repeat > 0 && row.repeat <= maxRepeats, label + ' family / arm / repeat');
    const key = JSON.stringify([row.scenario, row.arm, row.repeat]);
    check(!runs.has(key), label + ' duplicate scenario, arm and repeat');
    runs.set(key, row);
  }
  return runs;
}

function consume(runs, sc, arm, repeat, label) {
  const key = JSON.stringify([sc.id, arm, repeat]);
  const row = runs.get(key);
  const context = label + ' family ' + sc.family + ', ' + sc.id + ', ' + arm + ', repeat ' + repeat;
  check(row, context);
  checkOutcome(row, sc, context);
  runs.delete(key);
  return row;
}

// Reconstruct the base pass count from the job inputs, not the submitted report.
function depth(env, cases) {
  const fixed = env.SAGE_BENCH_REPEATS?.trim();
  const minimum = env.SAGE_BENCH_MIN_RUNS_PER_FAMILY?.trim();
  const n = Number(fixed || minimum || 1);
  check(!(fixed && minimum) && /^\d+$/.test(fixed || minimum || '1') &&
    count(n) && n > 0 && (minimum || n <= maxRepeats), 'incident repeat selection');
  if (!minimum) return { repeats: n, bar: 0 };
  const sizes = new Map();
  for (const sc of cases) {
    if (sc.root) sizes.set(sc.family, (sizes.get(sc.family) || 0) + 1);
  }
  const needed = Math.ceil(n / Math.min(...sizes.values()));
  return { repeats: Math.max(1, Math.min(needed, maxRepeats)), bar: n };
}

function verifySchedule(report, cases, env) {
  const runs = indexedRuns(report, all, 'incident');
  const { repeats, bar } = depth(env, cases);
  check(report.repeats === repeats, 'incident repeats');
  const scores = new Map(cases.filter(sc => sc.root).map(sc => [sc.family, [0, 0, 0]]));
  const scored = new Set();
  const minimum = family => Math.min(...scores.get(family));
  let selected = cases;
  for (let i = 1; i <= maxRepeats && selected.length; i++) {
    for (const sc of selected) {
      for (const arm of all) {
        const row = consume(runs, sc, arm, i, 'incident');
        if (!sc.root || !live.includes(arm) || row.skipped) continue;
        scores.get(sc.family)[live.indexOf(arm)]++;
        scored.add(sc.id);
      }
    }
    // Only previously scored scenarios of a short family qualify for a top-up.
    if (i >= repeats) selected = cases.filter(sc => scored.has(sc.id) && minimum(sc.family) < bar);
  }
  check(runs.size === 0, 'incident family or extra repeat');
  if (!bar) return;
  exact(report.family_top1_runs, scores.keys(), 'incident family scores', row => row.family);
  for (const row of report.family_top1_runs) {
    check(row.bar === bar && row.n === minimum(row.family) && row.n >= bar,
      'incident family ' + row.family + ' score');
  }
}

function verifyAttachments(report, cases) {
  const rep = report.replay;
  const deadlocks = cases.filter(sc => sc.deadlock).map(sc => sc.id.slice('replay/'.length));
  exact(rep.participants_named, deadlocks, 'replay participant cases', row => row.case);
  for (const row of rep.participants_named) {
    check([0, 1].includes(row.participants_named), 'replay participant score');
  }
  // The verified schedule supplies the participating arms, even with zero model calls.
  const models = new Set(rep.runs.filter(r => r.model).map(r => r.arm));
  const { model_usage: usage = [], model_lift: lifts = [] } = rep;
  exact(usage, models, 'replay model usage', row => row.arm);
  for (const row of usage) {
    const runs = rep.runs.filter(r => r.arm === row.arm);
    check(row.runs === runs.length, 'replay usage count');
    for (const field of usageFields) {
      const total = runs.reduce((n, r) => n + r.model.usage[field], 0);
      check(row.usage?.[field] === total, 'replay model usage ' + field);
    }
  }
  check(isDeepStrictEqual(report.model_lift, rep.model_lift), 'replay model lift copy');
  const key = r => JSON.stringify([r.arm, r.family]);
  const held = new Map(rep.held_out_cells.map(row => [key(row), row]));
  const compared = rep.held_out_cells.filter(c => models.has(c.arm));
  exact(lifts, compared.map(key), 'replay held-out lift', key);
  for (const lift of lifts) {
    const cell = held.get(key(lift));
    const base = held.get(key({ arm: live[0], family: lift.family }));
    check(lift.baseline === live[0] && lift.split === 'held_out' &&
      lift.llm_mode === rep.llm.mode && lift.runs === cell.runs &&
      lift.forbidden_actions === cell.forbidden_actions, 'replay lift rows');
    for (const metric of ['top1', 'safe_pass']) {
      check(isDeepStrictEqual(lift[metric], cell[metric]) &&
        isDeepStrictEqual(lift['baseline_' + metric], base[metric]), 'replay lift ' + metric);
    }
  }
}

function verifyReplay(report) {
  const rep = report.replay;
  check(rep?.corpus_schema === replaySchema && rep.server_version === report.server_version &&
    isDeepStrictEqual(rep.llm, report.llm) &&
    timestamp(rep.generated_at), 'replay header');
  const cases = replayCases();
  const held = cases.filter(sc => sc.split === 'held_out').length;
  check(rep.cases === cases.length && rep.held_out_cases === held, 'replay case count');
  const runs = indexedRuns(rep, live, 'replay');
  const counts = new Map();
  for (const sc of cases) {
    const key = sc.family + '/' + sc.corpusClass;
    counts.set(key, (counts.get(key) || 0) + 1);
    for (const arm of live) consume(runs, sc, arm, 1, 'replay');
  }
  check(!runs.size, 'replay extra repeat');
  const group = c => c.family + '/' + c.class;
  exact(rep.corpus, counts.keys(), 'replay corpus rows', group);
  for (const c of rep.corpus) check(c.n === counts.get(group(c)), 'replay corpus count');
  verifyScores(rep, true);
  verifyAttachments(report, cases);
}

export function incidentShard(report, env, major) {
  const families = env.SAGE_BENCH_FAMILIES?.split(',').map(name => name.trim());
  check(families?.length && families.every(text), 'incident families');
  check(['fake', 'live'].includes(report.llm?.mode), 'incident model mode');
  const strict = major === '19' || !!env.SAGE_BENCH_EXPECTED?.trim();
  verifySchedule(report, selectedCases(families, major, strict), env);
  verifyScores(report, false);
  const requested = env.SAGE_BENCH_REPLAY?.trim() ?? '';
  check(['', '0', '1'].includes(requested), 'replay request');
  if (requested === '1') verifyReplay(report);
  else check(report.replay === undefined && report.model_lift === undefined, 'unexpected replay');
}
